package itemactions

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The titles and extras of the leftovers tests.
const (
	lfGone    = "b1b1b1b1-0000-4000-8000-000000000001"
	lfStands  = "b2b2b2b2-0000-4000-8000-000000000002"
	lfNever   = "b3b3b3b3-0000-4000-8000-000000000003"
	lfExtra   = "c1c1c1c1-0000-4000-8000-000000000001"
	lfRemoved = "c2c2c2c2-0000-4000-8000-000000000002"
)

// leftLibrary is a library of one layout with a service whose removals tell a
// running step by its worker's last word.
type leftLibrary struct {
	st     *store.Store
	cfg    config.Config
	p      library.Paths
	svc    *Service
	layout string
}

func newLeftLibrary(t *testing.T, layout string) *leftLibrary {
	t.Helper()
	st := storetest.Open(t)
	if layout == "v2" {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	}
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir + "/library"}
	svc := New(st, cfg, processing.New(st.Pool()), nil).WithReencoder(retry.New(st, cfg.RetryPolicy(), nil, 0))
	svc.events = &fakeBus{}
	for _, d := range []string{cfg.NFSRoot, cfg.PackagesRoot, cfg.LibraryRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return &leftLibrary{st: st, cfg: cfg, p: library.PathsOf(cfg), svc: svc, layout: layout}
}

// movie adds a movie.
func (l *leftLibrary) movie(t *testing.T, id, title string) {
	t.Helper()
	storetest.AddItem(t, l.st, id, "movie", title, "")
}

// step puts a step of the item in status, its worker last heard ago ago.
func (l *leftLibrary) step(t *testing.T, id, step, status string, ago time.Duration) {
	t.Helper()
	storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = $2`, id, step)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, startedat, item_id, step, status)
		VALUES (gen_random_uuid()::varchar, localtimestamp - make_interval(secs => $4), localtimestamp - make_interval(secs => $4),
		localtimestamp - make_interval(secs => $4), $1, $2, $3)`, id, step, status, ago.Seconds())
}

// handoff is where the transcoder leaves the encodes of name, an id or
// extra-<id>.
func (l *leftLibrary) handoff(name string) string {
	if l.layout == "v2" {
		return filepath.Join(l.p.Work, library.WorkInbox, name)
	}
	return filepath.Join(l.cfg.PackagesRoot, "_inbox", name)
}

// pack is where the package of the movie id lies: its folder in the package
// store, or in the record.
func (l *leftLibrary) pack(id string) string {
	if l.layout == "v2" {
		return l.p.MovieDir(id)
	}
	return filepath.Join(l.cfg.PackagesRoot, "movies", id[:2], id)
}

// extraPack is where the package store has the package of the extra id.
func (l *leftLibrary) extraPack(id string) string {
	return filepath.Join(l.cfg.PackagesRoot, "extras", id[:2], id)
}

// write writes a file at each of rels in dir.
func write(t *testing.T, dir string, rels ...string) string {
	t.Helper()
	for _, rel := range rels {
		librarytest.Write(t, filepath.Join(dir, rel), []byte("some bytes"))
	}
	return dir
}

// packageFiles writes a package of the movie id as the packager of the layout
// does.
func (l *leftLibrary) packageFiles(t *testing.T, id string) string {
	t.Helper()
	if l.layout == "v2" {
		vid := "9" + id[1:]
		librarytest.WriteVersion(t, library.VersionDir(l.pack(id), vid), librarytest.Version{VersionID: vid, PackageID: library.NewID(),
			SourceIDs: []string{"s-" + id[:8]}, CreatedAt: "2026-10-06T10:00:00Z",
			// by the names the packager gives its files
			Files: map[string]string{"hls/master.m3u8": "#EXTM3U\n", "hls/v0/playlist.m3u8": "#EXTM3U\n", "hls/v0/init.mp4": "init",
				"hls/v0/seg-00001.m4s": "a segment", "subs/0.vtt": "WEBVTT\n", "trickplay/sprite-0001.jpg": "a sprite"}})
		return l.pack(id)
	}
	return write(t, l.pack(id), "manifest.json", "hls/master.m3u8", "hls/v0/init.mp4", "hls/v0/seg-00001.m4s", ".complete",
		".next/hls/v0/init.mp4")
}

// age has everything at and below each of paths last written ago ago.
func age(t *testing.T, ago time.Duration, paths ...string) {
	t.Helper()
	at := time.Now().Add(-ago)
	for _, path := range paths {
		var all []string
		if err := filepath.Walk(path, func(p string, fi os.FileInfo, err error) error {
			if err == nil && fi.Mode()&os.ModeSymlink == 0 {
				all = append(all, p)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for i := len(all) - 1; i >= 0; i-- { // a folder after what is in it
			if err := os.Chtimes(all[i], at, at); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// longAgo is longer ago than any step's timeout.
const longAgo = 48 * time.Hour

// states are the leftovers of the id ("" for all), each path's state.
func (l *leftLibrary) states(t *testing.T, id string) map[string]string {
	t.Helper()
	page, err := l.svc.Leftovers(context.Background(), id, 200, 0)
	if err != nil {
		t.Fatalf("Leftovers: %v", err)
	}
	if int(page.Total) != len(page.Rows) || len(page.Unread) > 0 {
		t.Errorf("leftovers: total %d of %d rows, unread %q", page.Total, len(page.Rows), page.Unread)
	}
	out := map[string]string{}
	for _, r := range page.Rows {
		out[r.Path] = r.State
	}
	return out
}

// listed says that the leftovers of id are those of want alone, in their
// states.
func (l *leftLibrary) listed(t *testing.T, when, id string, want map[string]string) {
	t.Helper()
	got := l.states(t, id)
	for path, state := range want {
		if got[path] != state {
			t.Errorf("%s: %s is %q, want %s", when, path, got[path], state)
		}
	}
	for path, state := range got {
		if want[path] == "" {
			t.Errorf("%s: listed %s (%s)", when, path, state)
		}
	}
}

// removeLeft removes the leftovers of id.
func (l *leftLibrary) removeLeft(t *testing.T, id string) graph.LeftoverRemoval {
	t.Helper()
	res, err := l.svc.RemoveLeftovers(context.Background(), id)
	if err != nil {
		t.Fatalf("RemoveLeftovers: %v", err)
	}
	return res
}

// remove removes the title with its files and packages, three days ago as the
// catalog tells it: before whatever a test then writes, however far back it
// ages it.
func (l *leftLibrary) remove(t *testing.T, id string) {
	t.Helper()
	res, err := l.svc.RemoveItem(context.Background(), id, true, true, "")
	if err != nil || !res.Deleted || len(res.Errors) > 0 {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	l.removedEarlier(t, 72*time.Hour)
}

func allGone(t *testing.T, when string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if exists(p) {
			t.Errorf("%s: %s is left", when, p)
		}
	}
}

func kept(t *testing.T, when string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if !exists(p) {
			t.Errorf("%s: %s went", when, p)
		}
	}
}

// A title removed before, during and after each of its transcode and its
// package: what is on disk then goes with it, and what a worker writes after it
// is listed and goes when asked.
func TestWhatARemovalLeavesIsDeletedOrListed(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		const heard, silent = time.Minute, 7 * time.Hour
		for _, c := range []struct {
			when string
			// before is what there is when the title is removed, and the steps
			// say; late is what a worker writes after that
			transcode, pack string
			handoff, packed bool
			late            []string
		}{
			{"before the transcode", "pending", "pending", false, false, []string{"handoff"}},
			{"during the transcode", "in_progress", "pending", true, false, []string{"handoff"}},
			{"between the two", "done", "pending", true, false, []string{"package"}},
			{"during the package", "done", "in_progress", true, true, []string{"package", "handoff"}},
			{"after both", "done", "done", false, true, []string{"handoff", "package"}},
		} {
			t.Run(c.when, func(t *testing.T) {
				l := newLeftLibrary(t, layout)
				ctx := context.Background()
				l.movie(t, lfGone, "A Film")
				handoff, pack := l.handoff(lfGone), l.pack(lfGone)
				if c.handoff {
					write(t, handoff, "prepared.mkv.partial", "v1.mkv", "first/v2.mkv", "renditions.json")
				}
				if c.packed {
					l.packageFiles(t, lfGone)
					if layout == "v2" { // the version the packager was asked to build
						storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state)
							VALUES ($1, $2, '{}', 'building')`, "9"+lfGone[1:], lfGone)
					}
				}
				running := c.transcode == "in_progress" || c.pack == "in_progress"
				l.step(t, lfGone, "transcode", c.transcode, heard)
				l.step(t, lfGone, "package", c.pack, heard)
				if running {
					// a worker that is heard keeps the title, and nothing of it is listed
					_, err := l.svc.RemoveItem(ctx, lfGone, true, true, "")
					refusal(t, err, codeItemBusy, "is running")
					l.listed(t, "a title that stands", "", map[string]string{})
					// one silent for longer than its timeout does not
					l.step(t, lfGone, "transcode", c.transcode, silent)
					l.step(t, lfGone, "package", c.pack, silent)
				}
				l.listed(t, "before the removal", "", map[string]string{})
				l.remove(t, lfGone)
				allGone(t, "the removal", handoff, pack)
				l.listed(t, "after the removal", "", map[string]string{})

				// what a worker writes now
				want := map[string]string{}
				var written []string
				for _, what := range c.late {
					path := handoff
					if what == "package" {
						path = l.packageFiles(t, lfGone)
					} else {
						write(t, handoff, "prepared.mkv", "v1.mkv", "renditions.json")
					}
					written = append(written, path)
					want[path] = leftWritten
				}
				l.listed(t, "while it may be written", "", want)
				if res := l.removeLeft(t, lfGone); res.Removed != 0 || len(res.Kept) != len(written) {
					t.Errorf("removed while written: %+v", res)
				}
				kept(t, "while it may be written", written...)

				age(t, longAgo, written...)
				for _, path := range written {
					want[path] = leftRemovable
				}
				l.listed(t, "once quiet", "", want)
				page, err := l.svc.Leftovers(ctx, lfGone, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				var size int64
				for _, r := range page.Rows {
					kind := leftHandoff
					if r.Path == pack {
						kind = leftPackage
					}
					if r.Title == nil || *r.Title != "A Film" || r.RemovedAt == nil || r.TitleID != lfGone || r.Kind != kind ||
						r.SizeBytes == nil || *r.SizeBytes == 0 {
						t.Errorf("row %+v", r)
						continue
					}
					size += *r.SizeBytes
				}
				res := l.removeLeft(t, lfGone)
				if int(res.Removed) != len(written) || len(res.Kept) != 0 || res.Bytes != size {
					t.Errorf("RemoveLeftovers: %+v; want %d removed of %d bytes", res, len(written), size)
				}
				allGone(t, "the leftovers removed", written...)
				l.listed(t, "after removing them", "", map[string]string{})
				kept(t, "the folders looked in", l.cfg.PackagesRoot, l.cfg.LibraryRoot)
			})
		}
	})
}

// What a worker writes of a removed title's extras is listed under the extra's
// id, and goes when asked.
func TestWhatIsLeftOfARemovedTitlesExtrasIsListed(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		l := newLeftLibrary(t, layout)
		l.movie(t, lfGone, "A Film")
		storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby)
			VALUES ($1, $2, 'trailer', 'Trailer', 'api')`, lfExtra, lfGone)
		l.remove(t, lfGone)
		handoff := write(t, l.handoff("extra-"+lfExtra), "prepared.mkv")
		pack := write(t, l.extraPack(lfExtra), "manifest.json", "hls/master.m3u8")
		replaced := write(t, l.extraPack(lfExtra)+".old-20261005T120000Z", "manifest.json")
		age(t, longAgo, handoff, pack, replaced)
		l.listed(t, "after the removal", lfExtra, map[string]string{handoff: leftRemovable, pack: leftRemovable, replaced: leftRemovable})
		page, err := l.svc.Leftovers(context.Background(), lfExtra, 1, 1)
		if err != nil || page.Total != 3 || len(page.Rows) != 1 || page.Rows[0].Title == nil || *page.Rows[0].Title != "A Film" {
			t.Errorf("the second page of one: %+v, %v", page, err)
		}
		if res := l.removeLeft(t, lfExtra); res.Removed != 3 {
			t.Errorf("RemoveLeftovers: %+v", res)
		}
		allGone(t, "the extra's leftovers removed", handoff, pack, replaced)
	})
}

// A folder of a title or an extra the catalog has is never listed, nor removed:
// a removed extra's is the sweep's.
func TestAFolderOfATitleThatStandsIsNeverALeftover(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		l := newLeftLibrary(t, layout)
		ctx := context.Background()
		l.movie(t, lfStands, "A Film")
		storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, removedat)
			VALUES ($1, $3, 'trailer', 'Trailer', 'api', NULL), ($2, $3, 'teaser', 'Teaser', 'api', now())`, lfExtra, lfRemoved, lfStands)
		paths := []string{
			write(t, l.handoff(lfStands), "prepared.mkv"),
			l.packageFiles(t, lfStands),
			write(t, filepath.Join(l.cfg.PackagesRoot, "shows", lfStands[:2], lfStands), "manifest.json"), // of the type it had
			write(t, l.handoff("extra-"+lfExtra), "prepared.mkv"),
			write(t, l.extraPack(lfRemoved), "manifest.json"),
		}
		age(t, longAgo, paths...)
		l.listed(t, "of titles that stand", "", map[string]string{})
		for _, id := range []string{lfStands, lfExtra, lfRemoved} {
			_, err := l.svc.RemoveLeftovers(ctx, id)
			refusal(t, err, codeTitleStands, "nothing was removed", id)
		}
		kept(t, "of titles that stand", paths...)
	})
}

// Only a folder provably a removed title's, that nothing holds and no worker
// writes, is removed: each other stays, listed with why.
func TestALeftoverThatCannotBeToldForSureStays(t *testing.T) {
	// each case makes the handoff (or the package) of a removed title hold one
	// thing against it, and answers what must survive
	link := func(t *testing.T, to, at string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(to, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		name, state, detail string
		make                func(t *testing.T, l *leftLibrary) (listed string, survive []string)
	}{
		{"a link to another title's package", leftLink, "link: ", func(t *testing.T, l *leftLibrary) (string, []string) {
			other := l.packageFiles(t, lfStands)
			at := l.handoff(lfGone)
			link(t, other, at)
			return at, []string{at, other}
		}},
		{"a link inside", leftLink, "link: ", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "prepared.mkv")
			other := write(t, filepath.Join(l.cfg.NFSRoot, "Other"), "Other.mkv")
			link(t, filepath.Join(other, "Other.mkv"), filepath.Join(at, "v1.mkv"))
			return at, []string{filepath.Join(at, "prepared.mkv"), filepath.Join(at, "v1.mkv"), other}
		}},
		{"the folder above it a link", leftLink, "link: ", func(t *testing.T, l *leftLibrary) (string, []string) {
			elsewhere := write(t, filepath.Join(l.cfg.PackagesRoot, "elsewhere", lfGone), "prepared.mkv")
			link(t, filepath.Dir(elsewhere), filepath.Join(l.cfg.PackagesRoot, "movies", lfGone[:2]))
			return filepath.Join(l.cfg.PackagesRoot, "movies", lfGone[:2], lfGone), []string{filepath.Join(elsewhere, "prepared.mkv")}
		}},
		{"a file another title names", leftInUse, "item: " + lfStands, func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "prepared.mkv")
			file(t, l.st, lfStands, filepath.Join(at, "prepared.mkv"))
			return at, []string{filepath.Join(at, "prepared.mkv")}
		}},
		{"a file another title names that is not there", leftInUse, "item: " + lfStands, func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "prepared.mkv")
			file(t, l.st, lfStands, filepath.Join(at, "v1.mkv"))
			return at, []string{filepath.Join(at, "prepared.mkv")}
		}},
		{"left aside, and another title names a file at its place", leftInUse, "item: " + lfStands, func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, asideOf(l.handoff(lfGone)), "prepared.mkv")
			file(t, l.st, lfStands, filepath.Join(l.handoff(lfGone), "prepared.mkv"))
			return at, []string{filepath.Join(at, "prepared.mkv")}
		}},
		{"a file another title reaches by a link", leftInUse, "item: " + lfStands, func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "prepared.mkv")
			other := filepath.Join(l.cfg.NFSRoot, "Other", "Other.mkv")
			link(t, filepath.Join(at, "prepared.mkv"), other)
			file(t, l.st, lfStands, other)
			return at, []string{filepath.Join(at, "prepared.mkv")}
		}},
		{"a file of another name in a handoff", leftOriginal, "A Film.mkv", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "prepared.mkv", "A Film.mkv")
			return at, []string{filepath.Join(at, "A Film.mkv"), filepath.Join(at, "prepared.mkv")}
		}},
		{"a disc image in a handoff", leftOriginal, "disc.iso", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "disc.iso")
			return at, []string{filepath.Join(at, "disc.iso")}
		}},
		{"a video beside a package", leftOriginal, "A Film.mp4", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, filepath.Join(l.cfg.PackagesRoot, "movies", lfGone[:2], lfGone), "manifest.json", "hls/v0/init.mp4", "A Film.mp4")
			return at, []string{filepath.Join(at, "A Film.mp4")}
		}},
		{"an original in a version's folder", leftOriginal, "original.mkv", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := filepath.Join(l.cfg.PackagesRoot, "movies", lfGone[:2], lfGone)
			version := filepath.Join(at, "versions", "99999999-0000-4000-8000-000000000001")
			write(t, version, "original.mkv")
			return at, []string{filepath.Join(version, "original.mkv")}
		}},
		// no video by its name, and yet not one of a version's own files
		{"a file the record takes for an original", leftOriginal, "the-source", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := filepath.Join(l.cfg.PackagesRoot, "movies", lfGone[:2], lfGone)
			version := filepath.Join(at, "versions", "99999999-0000-4000-8000-000000000001")
			write(t, version, "the-source")
			return at, []string{filepath.Join(version, "the-source")}
		}},
		{"a folder that cannot be read", leftUnreadable, "not read: ", func(t *testing.T, l *leftLibrary) (string, []string) {
			at := write(t, l.handoff(lfGone), "prepared.mkv", "shut/v1.mkv")
			shut := filepath.Join(at, "shut")
			if err := os.Chmod(shut, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(shut, 0o755) })
			return at, []string{filepath.Join(at, "prepared.mkv")}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			both(t, func(t *testing.T, layout string) {
				l := newLeftLibrary(t, layout)
				l.movie(t, lfGone, "A Film")
				l.movie(t, lfStands, "Another Film")
				l.remove(t, lfGone)
				at, survive := c.make(t, l)
				if c.state != leftUnreadable {
					age(t, longAgo, l.cfg.PackagesRoot, l.cfg.LibraryRoot)
				}
				var row *graph.Leftover
				page, err := l.svc.Leftovers(context.Background(), lfGone, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range page.Rows {
					if r.Path == at {
						row = &r
					}
				}
				if row == nil || row.State != c.state || row.Detail == nil || !strings.Contains(*row.Detail, c.detail) {
					t.Fatalf("listed %+v (%v); want %s, %s, saying %q", page.Rows, row, at, c.state, c.detail)
				}
				res := l.removeLeft(t, lfGone)
				if res.Removed != 0 || !slices.ContainsFunc(res.Kept, func(k graph.Leftover) bool { return k.Path == at && k.State == c.state }) {
					t.Errorf("RemoveLeftovers: %+v; want it kept", res)
				}
				kept(t, c.name, survive...)
			})
		})
	}
}

// A folder named by an id the catalog has no removal of is listed, and never
// removed; one whose name is no title's is not listed.
func TestAFolderTheCatalogNeverHadStays(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		l := newLeftLibrary(t, layout)
		never := []string{write(t, l.handoff(lfNever), "prepared.mkv"), write(t, l.handoff("extra-"+lfNever), "prepared.mkv"),
			write(t, l.pack(lfNever), "manifest.json")}
		other := write(t, l.handoff("tmp"), "prepared.mkv")
		misplaced := write(t, filepath.Join(l.cfg.PackagesRoot, "movies", "zz", lfNever), "manifest.json")
		age(t, longAgo, append(never, other, misplaced)...)
		want := map[string]string{}
		for _, p := range never {
			want[p] = leftUnknown
		}
		l.listed(t, "never in the catalog", "", want)
		if res := l.removeLeft(t, lfNever); res.Removed != 0 || len(res.Kept) != 3 {
			t.Errorf("RemoveLeftovers: %+v", res)
		}
		kept(t, "never in the catalog", append(never, other, misplaced)...)
	})
}

// A handoff is left alone for the transcode's timeout and a package for the
// package's, and every folder of an id while one of them may still be written.
func TestALeftoverIsLeftWhileAWorkerMayStillWriteIt(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		l := newLeftLibrary(t, layout)
		l.movie(t, lfGone, "A Film")
		l.remove(t, lfGone)
		handoff, pack := write(t, l.handoff(lfGone), "v1.mkv"), l.packageFiles(t, lfGone)
		age(t, 3*time.Hour, handoff, pack) // past a package's 2h, within a transcode's 6h
		l.listed(t, "the handoff written 3h ago", "", map[string]string{handoff: leftWritten, pack: leftWritten})
		if err := os.RemoveAll(handoff); err != nil {
			t.Fatal(err)
		}
		l.listed(t, "the package alone", "", map[string]string{pack: leftRemovable})
		age(t, time.Hour, pack)
		l.listed(t, "the package written 1h ago", "", map[string]string{pack: leftWritten})
		// one file written again deep in it
		age(t, longAgo, pack)
		var deep string
		_ = filepath.WalkDir(pack, func(path string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				deep = path
			}
			return nil
		})
		if err := os.Chtimes(deep, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
		l.listed(t, "a file written now", "", map[string]string{pack: leftWritten})
		kept(t, "all along", pack)
	})
}

// A folder a removal that was cut off left aside is a leftover of its id once
// the title is gone; an episode's folder left in a series that stands is one,
// and a removed series' folder that holds an episode still is in use.
func TestLeftoversAsideAndInASeriesFolder(t *testing.T) {
	l := newLeftLibrary(t, "v2")
	ctx := context.Background()
	storetest.AddItem(t, l.st, series, "series", "A Series", "")
	storetest.AddItem(t, l.st, episode1, "episode", "Pilot", series)
	storetest.AddItem(t, l.st, episode2, "episode", "Second", series)
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone)
	const master = "versions/99999999-0000-4000-8000-000000000001/hls/master.m3u8"
	aside := write(t, asideOf(l.p.MovieDir(lfGone)), master)
	l.remove(t, episode2)
	left := write(t, l.p.EpisodeDir(series, episode2), master)
	stands := write(t, l.p.EpisodeDir(series, episode1), "metadata.json")
	age(t, longAgo, l.cfg.LibraryRoot)
	l.listed(t, "aside and in a series", "", map[string]string{aside: leftRemovable, left: leftRemovable})
	if res := l.removeLeft(t, episode2); res.Removed != 1 {
		t.Errorf("RemoveLeftovers of the episode: %+v", res)
	}
	if res := l.removeLeft(t, lfGone); res.Removed != 1 {
		t.Errorf("RemoveLeftovers of the film: %+v", res)
	}
	allGone(t, "removed", aside, left)
	kept(t, "of what stands", stands, l.p.SeriesDir(series))

	// the series gone from the catalog, an episode's row still there
	storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_items SET parent_id = NULL WHERE id = $1`, episode1)
	if _, err := l.svc.st.DeleteItems(ctx, []string{series}, store.Deletion{By: "test"}); err != nil {
		t.Fatal(err)
	}
	age(t, longAgo, l.cfg.LibraryRoot)
	dir := l.p.SeriesDir(series)
	l.listed(t, "a series' folder with an episode's in it", "", map[string]string{dir: leftInUse})
	if res := l.removeLeft(t, series); res.Removed != 0 {
		t.Errorf("RemoveLeftovers of the series: %+v", res)
	}
	kept(t, "an episode's in a removed series' folder", stands)
}

// A folder looked in that cannot be read is said, and removing leftovers waits
// for no one and takes the lock a removal takes.
func TestLeftoversUnreadAndOneRemovalAtATime(t *testing.T) {
	l := newLeftLibrary(t, "legacy")
	ctx := context.Background()
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone)
	handoff := write(t, l.handoff(lfGone), "v1.mkv")
	age(t, longAgo, handoff)
	movies := filepath.Join(l.cfg.PackagesRoot, "movies")
	if err := os.MkdirAll(movies, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(movies, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(movies, 0o755) })
	page, err := l.svc.Leftovers(ctx, "", 0, 0)
	if err != nil || len(page.Unread) != 1 || page.Unread[0] != movies || len(page.Rows) != 1 {
		t.Errorf("Leftovers: %+v, %v; want the handoff, and %s unread", page, err, movies)
	}

	conn, err := l.st.Pool().Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	held := &removal{s: l.svc, conn: conn}
	if ok, err := held.lockRemoval(ctx, lfGone, false); err != nil || !ok {
		t.Fatalf("lock: %v, %v", ok, err)
	}
	_, err = l.svc.RemoveLeftovers(ctx, lfGone)
	refusal(t, err, codeItemBusy, "being removed already")
	kept(t, "while it is being removed", handoff)
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
		t.Fatal(err)
	}
	if res := l.removeLeft(t, lfGone); res.Removed != 1 {
		t.Errorf("RemoveLeftovers: %+v", res)
	}
	var refused *graph.ExtraRefused
	if _, err := l.svc.RemoveLeftovers(ctx, lfGone); errors.As(err, &refused) {
		t.Errorf("RemoveLeftovers of none: %v", err)
	}
}
