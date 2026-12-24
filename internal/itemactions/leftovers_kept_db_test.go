package itemactions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// removedEarlier has every removal the catalog told of told ago earlier.
func (l *leftLibrary) removedEarlier(t *testing.T, ago time.Duration) {
	t.Helper()
	storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_deleteditems SET deletedat = deletedat - make_interval(secs => $1)`, ago.Seconds())
	storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_removedextras SET removedat = removedat - make_interval(secs => $1)`, ago.Seconds())
}

// row is the leftover of id at path, and fails when there is none.
func (l *leftLibrary) row(t *testing.T, when, id, path string) graph.Leftover {
	t.Helper()
	page, err := l.svc.Leftovers(context.Background(), id, 200, 0)
	if err != nil {
		t.Fatalf("%s: Leftovers: %v", when, err)
	}
	for _, r := range page.Rows {
		if r.Path == path {
			return r
		}
	}
	t.Fatalf("%s: %s is not listed: %+v", when, path, page.Rows)
	return graph.Leftover{}
}

// stays says that the leftover of id at path is in state, saying detail, and
// that removing the id's leftovers leaves it and each of survive.
func (l *leftLibrary) stays(t *testing.T, when, id, path, state, detail string, survive ...string) {
	t.Helper()
	r := l.row(t, when, id, path)
	said := ""
	if r.Detail != nil {
		said = *r.Detail
	}
	if r.State != state || !strings.Contains(said, detail) {
		t.Errorf("%s: %s is %s, %q; want %s saying %q", when, path, r.State, said, state, detail)
	}
	res := l.removeLeft(t, id)
	if res.Removed != 0 || !slices.ContainsFunc(res.Kept, func(k graph.Leftover) bool { return k.Path == path }) {
		t.Errorf("%s: RemoveLeftovers: %+v; want %s kept", when, res, path)
	}
	kept(t, when, append(survive, path)...)
}

// A package its title's removal kept is no leftover to remove, also when it is
// the only copy.
func TestAPackageItsRemovalKeptStays(t *testing.T) {
	for _, files := range []bool{false, true} {
		v := newV2Library(t)
		l := &leftLibrary{st: v.st, cfg: v.cfg, p: v.p, svc: v.svc, layout: "v2"}
		_, version := v.title(t, v2Retired, "movie", "", true)
		v.retire(t, v2Retired)
		dir := l.p.MovieDir(v2Retired)
		age(t, longAgo, dir)
		res, err := l.svc.RemoveItem(context.Background(), v2Retired, files, false, "")
		if err != nil || !res.Deleted {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		l.stays(t, "the record kept by its removal", v2Retired, dir, leftKept, "", version)
	}

	l := newLeftLibrary(t, "legacy")
	l.movie(t, lfGone, "A Film")
	pack := l.packageFiles(t, lfGone)
	file(t, l.st, lfGone, filepath.Join(pack, "manifest.json"))
	storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_playbackassets SET kind = 'packaged' WHERE item_id = $1`, lfGone)
	age(t, longAgo, pack)
	res, err := l.svc.RemoveItem(context.Background(), lfGone, false, false, "")
	if err != nil || !res.Deleted {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	l.stays(t, "the package kept by its removal", lfGone, pack, leftKept, "", filepath.Join(pack, "manifest.json"))
}

// A package folder is removable only when everything in it, and the folder, was
// written after the removal, by more than the storage's clock may be off.
func TestOnlyAFolderWrittenWhollyAfterItsRemovalIsRemovable(t *testing.T) {
	l := newLeftLibrary(t, "legacy")
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone) // told 72h ago
	const removed = 72 * time.Hour
	pack := l.packageFiles(t, lfGone)
	age(t, removed+time.Hour, pack)
	l.stays(t, "written before the removal", lfGone, pack, leftKept, "")
	age(t, removed-5*time.Minute, pack)
	l.stays(t, "written five minutes after it", lfGone, pack, leftKept, "")

	old := time.Now().Add(-removed - time.Hour)
	for _, one := range []string{filepath.Join(pack, "hls", "v0", "init.mp4"), filepath.Join(pack, "hls"), pack} {
		age(t, removed-15*time.Minute, pack)
		if err := os.Chtimes(one, old, old); err != nil {
			t.Fatal(err)
		}
		l.stays(t, "one entry older than the removal: "+one, lfGone, pack, leftKept, "")
	}

	age(t, removed-15*time.Minute, pack)
	l.listed(t, "written a quarter of an hour after it", "", map[string]string{pack: leftRemovable})
	if res := l.removeLeft(t, lfGone); res.Removed != 1 {
		t.Errorf("RemoveLeftovers: %+v", res)
	}
}

// A folder that holds a record written after the removal, an attached subtitle,
// or a source's copy of a subtitle file, can be taken in again or holds what no
// worker makes again, and is never removed.
func TestAFolderThatCanBeTakenInAgainStays(t *testing.T) {
	vid := "9" + lfGone[1:]
	attached := filepath.Join("versions", vid, "subs", "attached-"+strings.Repeat("ab", 32)+".en.vtt")
	for _, c := range []struct {
		layout, file string
	}{
		{"v2", "item.json"},
		{"v2", "metadata.json"},
		{"v2", attached},
		{"v2", filepath.Join("sources", "s1", "subtitle-1.en.srt")},
		{"v2", filepath.Join("sources", "s1", "subtitle-2.pt-br.forced.sdh.ass")},
		{"legacy", filepath.Join("subs", "attached-"+strings.Repeat("cd", 32)+".de.forced.vtt")},
	} {
		l := newLeftLibrary(t, c.layout)
		l.movie(t, lfGone, "A Film")
		l.remove(t, lfGone)
		l.removedEarlier(t, 200*24*time.Hour)
		pack := l.packageFiles(t, lfGone)
		write(t, pack, c.file)
		age(t, 30*24*time.Hour, pack)
		l.stays(t, c.file+" written after the removal", lfGone, pack, leftRestorable, filepath.Base(c.file), filepath.Join(pack, c.file))
	}

	// a record from before the removal is one it kept
	l := newLeftLibrary(t, "v2")
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone)
	pack := l.packageFiles(t, lfGone)
	write(t, pack, "item.json", "metadata.json")
	age(t, 30*24*time.Hour, pack)
	l.stays(t, "a record older than the removal", lfGone, pack, leftKept, "")
}

// The checksums the catalog writes beside a title's item.json are no file that may
// be an original: the folder is judged by its record as without them, taken in
// again when it was written after the removal and kept when before.
func TestALeftoversChecksumsChangeNothing(t *testing.T) {
	for _, sums := range []bool{false, true} {
		for state, removed := range map[string]time.Duration{leftRestorable: 200 * 24 * time.Hour, leftKept: 72 * time.Hour} {
			l := newLeftLibrary(t, "v2")
			l.movie(t, lfGone, "A Film")
			l.remove(t, lfGone)
			l.removedEarlier(t, removed)
			pack := l.packageFiles(t, lfGone)
			write(t, pack, library.ItemFile)
			if sums {
				write(t, pack, library.SumsFile)
			}
			age(t, 30*24*time.Hour, pack)
			l.stays(t, fmt.Sprintf("checksums %v", sums), lfGone, pack, state, "", filepath.Join(pack, library.ItemFile))
		}
	}
}

// A removed series' folder that holds an episode the catalog never removed is
// not told for sure, as a whole.
func TestAnEpisodeNeverRemovedKeepsItsSeriesFolder(t *testing.T) {
	const unknown = "e9e9e9e9-0000-4000-8000-000000000009"
	l := newLeftLibrary(t, "v2")
	storetest.AddItem(t, l.st, series, "series", "A Series", "")
	storetest.AddItem(t, l.st, episode1, "episode", "Pilot", series)
	l.remove(t, series)
	dir := l.p.SeriesDir(series)
	late := write(t, l.p.EpisodeDir(series, episode1), "versions/99999999-0000-4000-8000-000000000001/hls/master.m3u8")
	age(t, longAgo, dir)
	l.listed(t, "a removed episode's alone", "", map[string]string{dir: leftRemovable})
	never := write(t, l.p.EpisodeDir(series, unknown), "versions/99999999-0000-4000-8000-000000000001/hls/master.m3u8")
	age(t, longAgo, dir)
	l.stays(t, "with an episode never removed", series, dir, leftUnknown, unknown, late, never)
}

// Every file that has no name a worker or the catalog gives keeps its folder,
// whatever it is called.
func TestAFileNoWorkerWritesKeepsItsFolder(t *testing.T) {
	vid := "9" + lfGone[1:]
	handoff := []string{"A Film.flv", "VIDEO_TS/VTS_01_1.VOB", "A Film.divx", "A Film.mkv.part", "A Film", "A Film.MKV", "A Film.rmvb",
		"A Film.mts", "subs/A Film.mkv", "later/v1.mkv", "first/later/prepared.mkv", "prepared.mkv.tmp", "notes.txt", "hls/v0/init.mp4"}
	pack := []string{"A Film.flv", "VIDEO_TS/VTS_01_1.VOB", "A Film", "subs/A Film.mkv", "trailers/A Film.mkv", "metadata/A Film.mkv",
		"hls/v0/A Film.mkv", "hls/A Film.m4s", "hls/v0/s1.m4s", "trickplay/A Film.mp4", "prepared.mkv"}
	record := []string{"A Film.flv", "prepared.mkv", "sources/s1/original.mkv", "sources/s1/subtitle-1.en.mkv", "metadata/A Film.jpg",
		"versions/" + vid + "/original.mkv", "versions/" + vid + "/the-source", "versions/" + vid + "/hls/A Film.mkv",
		"versions/" + vid + "/manifest.json",
		"extras/x1/A Film.mkv"}
	both(t, func(t *testing.T, layout string) {
		l := newLeftLibrary(t, layout)
		l.movie(t, lfGone, "A Film")
		l.remove(t, lfGone)
		names := pack
		if layout == "v2" {
			names = record
		}
		// one folder at a time: removing an id's leftovers takes all of them
		for _, folder := range []struct {
			make  func() string
			names []string
		}{{func() string { return write(t, l.handoff(lfGone), "prepared.mkv") }, handoff},
			{func() string { return l.packageFiles(t, lfGone) }, names}} {
			at := folder.make()
			for _, name := range folder.names {
				path := filepath.Join(at, name)
				write(t, at, name)
				age(t, longAgo, at)
				l.stays(t, layout+": "+name, lfGone, at, leftOriginal, path, path)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.RemoveAll(at); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// Every file a worker or the catalog writes goes with its folder.
func TestEveryFileAWorkerWritesGoesWithItsFolder(t *testing.T) {
	vid := "9" + lfGone[1:]
	handoff := []string{"prepared.mkv", "prepared.mkv.partial", "v1.mkv", "v12.mkv.partial", "renditions.json", "renditions.json.partial",
		"first/prepared.mkv", "again/v3.mkv.partial", "again/renditions.json", ".transcoder-k2j4", "first/.transcoder-9f", ".DS_Store"}
	pack := []string{"manifest.json", "manifest.json.tmp", ".complete", ".failed", ".next/.packaging", ".next/hls/v0/init.mp4",
		"hls/master.m3u8", "hls/.shaka-master.m3u8", "hls/v0/init.mp4", "hls/v0/init.mp4.tmp", "hls/v0/seg-00001.m4s",
		"hls/a0/playlist.m3u8", "hls/s0/seg-100000.vtt", "hls/v0/iframes.m3u8", "hls/v1/.shaka-master.m3u8", "subs/0.vtt", "subs/1.ass",
		"subs/2.sup", "subs/3.idx", "subs/3.sub", "subs/4.dvb", "subs/fonts/0.ttf", "subs/fonts/1.bin", "trickplay/sprite-0001.jpg",
		"trickplay/thumbnails.vtt", "hls.old-20261005T120000.000001Z/v0/init.mp4", "manifest.json.old-20261005T120000.000001Z",
		"Thumbs.db", "hls/v0/._seg-00001.m4s"}
	record := []string{".item.json.tmp-0a1b2c3d", "metadata/" + strings.Repeat("ab", 32) + ".jpg",
		"events/20261005T120000Z-abcdef01-added/event.json", "events/20261005T120000Z-abcdef01-added/checksums.sha256",
		"sources/s1/source.json", "sources/s1/ffprobe.json", "sources/s1/checksums.sha256", "sources/s1/.copy", "sources/s1/.copy-1", "extras/x1/extra.json",
		"extras/x1/checksums.sha256", "extras/x1/package.json", "extras/x1/.complete", "extras/x1/hls/master.m3u8"}
	// a version's folder holds its record beside the folders of its package
	for _, name := range []string{"version.json", "checksums.sha256", "package.json", ".complete"} {
		record = append(record, "versions/"+vid+"/"+name)
	}
	for _, name := range pack {
		if strings.Contains(name, "/") {
			record = append(record, "versions/"+vid+"/"+name)
		}
	}
	both(t, func(t *testing.T, layout string) {
		l := newLeftLibrary(t, layout)
		l.movie(t, lfGone, "A Film")
		l.remove(t, lfGone)
		names := pack
		if layout == "v2" {
			names = record
		}
		at, in := write(t, l.handoff(lfGone), handoff...), write(t, l.pack(lfGone), names...)
		age(t, longAgo, at, in)
		l.listed(t, "what the workers write", "", map[string]string{at: leftRemovable, in: leftRemovable})
		if res := l.removeLeft(t, lfGone); res.Removed != 2 {
			t.Errorf("RemoveLeftovers: %+v", res)
			for _, kept := range res.Kept {
				if kept.Detail != nil {
					t.Errorf("kept %s: %s", kept.Path, *kept.Detail)
				}
			}
		}
		allGone(t, "what the workers write", at, in)
	})
}

// A removal keeps a handoff that holds a file no worker writes, or one it
// cannot read, whatever it was asked to delete, and says so before and after.
func TestARemovalKeepsAHandoffThatHoldsAFileNoWorkerWrites(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, files := range []bool{false, true} {
			l := newLeftLibrary(t, layout)
			ctx := context.Background()
			l.movie(t, lfGone, "A Film")
			storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby)
				VALUES ($1, $2, 'trailer', 'Trailer', 'api')`, lfExtra, lfGone)
			handoffs := []string{filepath.Join(l.cfg.PackagesRoot, "_inbox", lfGone),
				filepath.Join(l.cfg.PackagesRoot, "_inbox", "extra-"+lfExtra)}
			if layout == "v2" {
				handoffs = append(handoffs, l.p.InboxDir(lfGone), l.p.ExtraInboxDir(lfExtra))
			}
			for _, h := range handoffs {
				write(t, h, "prepared.mkv", "A Film.mkv")
			}
			plan, err := l.svc.PreviewRemoval(ctx, lfGone)
			if err != nil || plan.Packages != 0 {
				t.Errorf("preview: %+v, %v; want no package counted", plan, err)
			}
			res, err := l.svc.RemoveItem(ctx, lfGone, files, true, "")
			if err != nil || !res.Deleted || res.PackagesRemoved != 0 {
				t.Fatalf("RemoveItem: %+v, %v", res, err)
			}
			for _, h := range handoffs {
				film := filepath.Join(h, "A Film.mkv")
				kept(t, "a handoff with a film", film, filepath.Join(h, "prepared.mkv"))
				says := func(all []string) bool {
					return slices.ContainsFunc(all, func(s string) bool { return strings.Contains(s, film) })
				}
				if !says(plan.Kept) || !says(res.Errors) {
					t.Errorf("%s is not named: preview %q, answer %q", film, plan.Kept, res.Errors)
				}
			}
		}

		l := newLeftLibrary(t, layout)
		l.movie(t, lfGone, "A Film")
		h := write(t, filepath.Join(l.cfg.PackagesRoot, "_inbox", lfGone), "prepared.mkv", "shut/v1.mkv")
		shut := filepath.Join(h, "shut")
		if err := os.Chmod(shut, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })
		res, err := l.svc.RemoveItem(context.Background(), lfGone, true, true, "")
		if err != nil || !res.Deleted || !slices.ContainsFunc(res.Errors, func(s string) bool { return strings.Contains(s, shut) }) {
			t.Errorf("RemoveItem of a handoff not read: %+v, %v", res, err)
		}
		kept(t, "a handoff not read", filepath.Join(h, "prepared.mkv"))
	})
}

// What comes to hold a leftover after it was judged is asked for once more,
// right before it goes.
func TestALeftoverIsAskedForOnceMoreBeforeItGoes(t *testing.T) {
	l := newLeftLibrary(t, "legacy")
	l.movie(t, lfGone, "A Film")
	l.movie(t, lfStands, "Another Film")
	l.remove(t, lfGone)
	handoff := write(t, l.handoff(lfGone), "prepared.mkv")
	age(t, longAgo, handoff)
	was := leftoversJudged
	t.Cleanup(func() { leftoversJudged = was })
	leftoversJudged = func() { file(t, l.st, lfStands, filepath.Join(handoff, "prepared.mkv")) }
	res := l.removeLeft(t, lfGone)
	if res.Removed != 0 || len(res.Kept) != 1 || res.Kept[0].State != leftInUse {
		t.Errorf("RemoveLeftovers: %+v; want it in use", res)
	}
	kept(t, "named meanwhile", filepath.Join(handoff, "prepared.mkv"))

	// a file no worker writes, put there after the folder was judged
	l.movie(t, lfNever, "A Third Film")
	l.remove(t, lfNever)
	handoff = write(t, l.handoff(lfNever), "prepared.mkv")
	age(t, longAgo, handoff)
	leftoversJudged = func() { write(t, handoff, "A Film.mkv") }
	res = l.removeLeft(t, lfNever)
	if res.Removed != 0 || len(res.Kept) != 1 || res.Kept[0].State != leftOriginal {
		t.Errorf("RemoveLeftovers: %+v; want it kept for the film", res)
	}
	kept(t, "put there meanwhile", filepath.Join(handoff, "A Film.mkv"), filepath.Join(handoff, "prepared.mkv"))
}

// Removing leftovers takes the id's lock, as whoever writes the catalog's rows
// of it does, and looks for the id once it has it.
func TestRemovingLeftoversWaitsForTheIdsLock(t *testing.T) {
	l := newLeftLibrary(t, "legacy")
	ctx := context.Background()
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone)
	handoff := write(t, l.handoff(lfGone), "prepared.mkv")
	age(t, longAgo, handoff)

	tx, err := l.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := library.LockItem(ctx, tx, lfGone); err != nil {
		t.Fatal(err)
	}
	var holder int
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := l.svc.RemoveLeftovers(ctx, lfGone)
		done <- err
	}()
	over := time.After(20 * time.Second)
	for waits := false; !waits; {
		select {
		case err := <-done:
			t.Fatalf("RemoveLeftovers did not wait: %v; the handoff is there: %v", err, exists(handoff))
		case <-over:
			t.Fatal("RemoveLeftovers neither waits nor ends")
		case <-time.After(20 * time.Millisecond):
			if err := l.st.Pool().QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE $1 = ANY(pg_blocking_pids(pid)))`, holder).Scan(&waits); err != nil {
				t.Fatal(err)
			}
		}
	}
	// the id is taken in again meanwhile
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		VALUES ($1, 'movie', 'A Film', now(), now())`, lfGone); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	refusal(t, <-done, codeTitleStands, "nothing was removed")
	kept(t, "taken in again", handoff)
}

// A folder the configuration names by no full path is not looked in.
func TestAFolderNamedByNoFullPathIsNotLookedIn(t *testing.T) {
	st := storetest.Open(t)
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	storetest.AddItem(t, st, lfGone, "movie", "A Film", "")
	if _, err := st.DeleteItems(context.Background(), []string{lfGone}, store.Deletion{By: "test"}); err != nil {
		t.Fatal(err)
	}
	handoff := write(t, filepath.Join("packages", "_inbox", lfGone), "prepared.mkv")
	age(t, longAgo, handoff)
	svc := New(st, config.Config{PackagesRoot: "packages"}, processing.New(st.Pool()), nil)
	page, err := svc.Leftovers(context.Background(), "", 0, 0)
	if err != nil || len(page.Rows) != 0 {
		t.Errorf("Leftovers: %+v, %v", page, err)
	}
	if res, err := svc.RemoveLeftovers(context.Background(), lfGone); err != nil || res.Removed != 0 {
		t.Errorf("RemoveLeftovers: %+v, %v", res, err)
	}
	kept(t, "under a relative folder", handoff)
}

// A person the deletion log tells of is no title the catalog removed.
func TestAPersonIsNoRemovedTitle(t *testing.T) {
	l := newLeftLibrary(t, "legacy")
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedat, deletedby)
		VALUES ($1, 'person', 'A Person', localtimestamp - interval '30 days', 'test')`, lfNever)
	handoff := write(t, l.handoff(lfNever), "prepared.mkv")
	age(t, longAgo, handoff)
	l.stays(t, "a person's id", lfNever, handoff, leftUnknown, "")
}

// The leftovers of one id are looked for where that id can lie, and a folder
// there that cannot be read is said.
func TestTheLeftoversOfOneIdAreLookedForInItsPlaces(t *testing.T) {
	ctx := context.Background()
	l := newLeftLibrary(t, "legacy")
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone)
	handoff := write(t, l.handoff(lfGone), "prepared.mkv")
	age(t, longAgo, handoff)
	shut := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(path, 0o755) })
		return path
	}
	other := shut(filepath.Join(l.cfg.PackagesRoot, "movies", "ff"))
	all, err := l.svc.Leftovers(ctx, "", 0, 0)
	if err != nil || !slices.Equal(all.Unread, []string{other}) {
		t.Errorf("Leftovers of all: unread %q, %v; want %s", all.Unread, err, other)
	}
	one, err := l.svc.Leftovers(ctx, lfGone, 0, 0)
	if err != nil || len(one.Unread) != 0 || len(one.Rows) != 1 {
		t.Errorf("Leftovers of one id: %+v, %v", one, err)
	}
	own := shut(filepath.Join(l.cfg.PackagesRoot, "shows", lfGone[:2]))
	res := l.removeLeft(t, lfGone)
	if res.Removed != 1 || !slices.Equal(res.Unread, []string{own}) {
		t.Errorf("RemoveLeftovers: %+v; want the handoff removed, %s unread", res, own)
	}

	// an episode never removed, in a series that stands
	v := newLeftLibrary(t, "v2")
	storetest.AddItem(t, v.st, series, "series", "A Series", "")
	at := write(t, v.p.EpisodeDir(series, lfNever), "versions/99999999-0000-4000-8000-000000000001/hls/master.m3u8")
	v.listed(t, "asked by its id", lfNever, map[string]string{at: leftUnknown})
}
