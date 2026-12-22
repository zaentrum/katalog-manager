package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C6 of the specification: a scan of a library, and the files it lists.

// ended waits for the scan of the job to end, and answers it.
func ended(t *testing.T, st *store.Store, id string) *model.ScanJob {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		job, err := st.GetScanJob(context.Background(), id)
		if err != nil || job == nil {
			t.Fatalf("the scan %s: %v %v", id, job, err)
		}
		if job.Status != "running" {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("the scan %s did not end", id)
		}
	}
}

// scanned scans the library as a request for it does, and answers the scan and
// its files, "outcome kind folder/path", by path.
func (f *legacy) scanned(t *testing.T, id string) (*model.ScanJob, string) {
	t.Helper()
	job, err := f.s.TriggerLibrary(context.Background(), id, model.ScanByAdmin("anna"))
	if err != nil {
		t.Fatal(err)
	}
	return ended(t, f.st, job), listed(t, f.st, job)
}

func listed(t *testing.T, st *store.Store, job string) string {
	t.Helper()
	files, _, err := st.ScanFiles(context.Background(), store.ScanFileFilter{Scan: job, AtOnce: 1000})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range files {
		at := x.Path
		if x.Folder != "" {
			at = x.Folder + "/" + x.Path
		}
		out = append(out, x.Outcome+" "+x.Kind+" "+at)
	}
	return strings.Join(out, "\n")
}

// missing are the files marked gone, by their place under dir.
func missing(t *testing.T, st *store.Store, dir string) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(replace(path, $1, ''), ' ' ORDER BY path), '')
		FROM com_nalet_katalog_playbackassets WHERE missingsince IS NOT NULL`, dir+"/").Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// held is a scan that stops where it looks for the files that are gone, until
// it is let go.
type held struct {
	at, on chan struct{}
}

func hold(s *Scanner) *held {
	h := &held{make(chan struct{}), make(chan struct{})}
	first := true
	s.looking = func() {
		if first {
			first = false
			close(h.at)
			<-h.on
		}
	}
	return h
}

func (h *held) wait(t *testing.T) {
	t.Helper()
	select {
	case <-h.at:
	case <-time.After(30 * time.Second):
		t.Fatal("the scan did not come to where it is held")
	}
}

// another is another instance of the service on the same catalog and disks.
func (f *legacy) another() *Scanner {
	s := New(f.st, f.s.cfg, processing.New(f.st.Pool()), nil)
	s.runner = "elsewhere/00000000"
	return s
}

func films(t *testing.T, names ...string) (f *legacy, dir string) {
	t.Helper()
	f = newShare(t, storetest.Open(t))
	addFolder(t, f.st, "films", "movies", "/films")
	dir = filepath.Join(filepath.Dir(f.root), "films")
	for _, n := range names {
		writeTo(t, dir, n)
	}
	return f, dir
}

const sintel, bunny, steel = "Sintel (2010)/Sintel (2010).mkv", "Big Buck Bunny (2008)/Big Buck Bunny (2008).mkv",
	"Tears of Steel (2012)/Tears of Steel (2012).mkv"

// One scan of a library runs at a time, over every instance of the service: one
// asked for while it runs is answered with it. Another library's waits for none.
// The files it lists are there while it runs.
func TestLC6OneScanOfALibraryRunsAtATime(t *testing.T) {
	f, _ := films(t, sintel)
	addFolder(t, f.st, "kids", "shows", "/kids")
	writeTo(t, filepath.Dir(f.root), "kids/Pioneer One/Pioneer.One.S01E01.mkv")
	h := hold(f.s)
	f.s.listEvery = 10 * time.Millisecond
	ctx := context.Background()
	first, err := f.s.TriggerLibrary(ctx, "films", model.ScanByAdmin("anna"))
	if err != nil {
		t.Fatal(err)
	}
	h.wait(t)
	other := f.another()
	for _, s := range []*Scanner{f.s, other} {
		if again, err := s.TriggerLibrary(ctx, "films", model.ScanByService); err != nil || again != first {
			t.Errorf("asked for a second scan while %s runs: %s, %v", first, again, err)
		}
	}
	kids, err := other.TriggerLibrary(ctx, "kids", model.ScanByService)
	if err != nil {
		t.Fatal(err)
	}
	if job := ended(t, f.st, kids); job.Status != "done" || *job.Added != 1 {
		t.Errorf("the other library's scan: %s, %d added", job.Status, *job.Added)
	}
	for deadline := time.Now().Add(20 * time.Second); listed(t, f.st, first) != "added added media:/films/"+sintel; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("while it runs the scan lists %q", listed(t, f.st, first))
		}
	}
	job, err := f.st.GetScanJob(ctx, first)
	if err != nil || job.Status != "running" || *job.Added != 1 || *job.FilesSeen != 1 || *job.StartedBy != "anna" || *job.Trigger != "admin" ||
		*job.LibraryID != "films" || *job.Scope != "full" {
		t.Errorf("while it runs: %+v, %v", job, err)
	}
	close(h.on)
	if job := ended(t, f.st, first); job.Status != "done" {
		t.Errorf("the scan ended %s", job.Status)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`); n != 2 {
		t.Errorf("%d scans were made, want 2", n)
	}
	if next, _ := f.scanned(t, "films"); next.ID == first {
		t.Error("a scan asked for once the first ended is the first")
	}
}

// Many ask for a scan of a library at the same moment: one is made.
func TestLC6ManyAskForAScanAtOnce(t *testing.T) {
	f, _ := films(t)
	ids := make(chan string, 20)
	for i := range 20 {
		go func() {
			job, _, err := f.st.StartLibraryScan(context.Background(), "films", model.ScanByService, fmt.Sprint("host/", i))
			if err != nil {
				t.Error(err)
				ids <- ""
				return
			}
			ids <- job.ID
		}()
	}
	got := map[string]bool{}
	for range 20 {
		got[<-ids] = true
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`); n != 1 || len(got) != 1 {
		t.Errorf("20 askers made %d scans and were answered %d", n, len(got))
	}
}

// A scan that ran as the service stopped ends failed and says so, one that
// hangs too, and none starts after it. One the service left running, as it
// crashed, is failed at its next start, and the library can be scanned again.
func TestLC6AScanThatWasCutShortSaysSo(t *testing.T) {
	ctx := context.Background()
	f, dir := films(t, sintel, bunny)
	f.scanned(t, "films")
	if err := os.RemoveAll(filepath.Join(dir, "Sintel (2010)")); err != nil {
		t.Fatal(err)
	}
	cut := func(what, id string) {
		t.Helper()
		if job := ended(t, f.st, id); job.Status != "failed" || job.ErrorMessage == nil || *job.ErrorMessage != InterruptedReason || job.FinishedAt == nil {
			t.Errorf("%s: %+v", what, job)
		}
	}
	h := hold(f.s)
	id, err := f.s.TriggerLibrary(ctx, "films", model.ScanByService)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(t)
	f.s.Stop(50 * time.Millisecond)
	cut("the scan that hangs as the service stops", id)
	close(h.on)
	f.s.running.Wait()
	cut("that scan once it goes on", id)
	if m := missing(t, f.st, dir); m != "" {
		t.Errorf("the scan that was stopped marked %s", m)
	}
	if _, err := f.s.TriggerLibrary(ctx, "films", model.ScanByService); err == nil {
		t.Error("a scan starts in a service that stops")
	}

	// One that walks ends at its next file, before the wait is over.
	walks := f.another()
	h = hold(walks)
	if id, err = walks.TriggerLibrary(ctx, "films", model.ScanByService); err != nil {
		t.Fatal(err)
	}
	h.wait(t)
	time.AfterFunc(50*time.Millisecond, func() { close(h.on) })
	start := time.Now()
	walks.Stop(20 * time.Second)
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the service waited %s for it", took)
	}
	cut("the scan that walks as the service stops", id)

	// A crash.
	before := Runner()[:strings.LastIndexByte(Runner(), '/')] + "/00000000"
	job, _, err := f.st.StartLibraryScan(ctx, "films", model.ScanByService, before)
	if err != nil {
		t.Fatal(err)
	}
	next := New(f.st, f.s.cfg, processing.New(f.st.Pool()), nil)
	if again, err := next.TriggerLibrary(ctx, "films", model.ScanByService); err != nil || again != job.ID {
		t.Fatalf("before it is failed: %s, %v", again, err)
	}
	if n, err := next.FailInterrupted(ctx); err != nil || n != 1 {
		t.Fatalf("at the start: %d, %v", n, err)
	}
	cut("the scan of a service that crashed", job.ID)
	f.s = next
	if job, files := f.scanned(t, "films"); job.Status != "done" || files != "gone gone media:/films/"+sintel {
		t.Errorf("the scan after: %s\n%s", job.Status, files)
	}
}

// A scan that was taken for lost, whose library another scans by now, marks
// nothing, lists nothing, and does not touch how it was ended.
func TestLC6AScanTakenForLostStops(t *testing.T) {
	ctx := context.Background()
	f, dir := films(t, sintel, bunny)
	f.scanned(t, "films")
	if err := os.RemoveAll(filepath.Join(dir, "Sintel (2010)")); err != nil {
		t.Fatal(err)
	}
	h := hold(f.s)
	id, err := f.s.TriggerLibrary(ctx, "films", model.ScanByService)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET status = 'failed', errormessage = 'timed out', finishedat = now() WHERE id = $1`, id)
	close(h.on)
	f.s.running.Wait()
	job := ended(t, f.st, id)
	if job.Status != "failed" || *job.ErrorMessage != "timed out" || missing(t, f.st, dir) != "" || listed(t, f.st, id) != "" {
		t.Errorf("the lost scan: %s %q, it marked %q and lists %q", job.Status, *job.ErrorMessage, missing(t, f.st, dir), listed(t, f.st, id))
	}
}

// rows tells every row of the tables a scan writes, each by the transaction
// that wrote it last.
func rows(t *testing.T, st *store.Store) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), `SELECT concat_ws(E'\n',
		(SELECT string_agg(xmin::text || ' ' || title || ' ' || modifiedat, E'\n' ORDER BY id) FROM com_nalet_katalog_items),
		(SELECT string_agg(xmin::text || ' ' || path, E'\n' ORDER BY id) FROM com_nalet_katalog_playbackassets),
		(SELECT string_agg(xmin::text || ' ' || path, E'\n' ORDER BY id) FROM com_nalet_katalog_subtitleassets),
		(SELECT string_agg(xmin::text || ' ' || step, E'\n' ORDER BY id) FROM com_nalet_katalog_itemprocessingsteps))`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A file the catalog knows as it is writes nothing at a scan. One of a catalog
// from before migration 066 has its time kept at its first scan, without a word;
// its title is not marked changed.
func TestLC6AnUnchangedFileWritesNothing(t *testing.T) {
	f, dir := films(t, sintel, bunny)
	addFolder(t, f.st, "kids", "shows", "/kids")
	share := filepath.Dir(f.root)
	writeTo(t, dir, "Sintel (2010)/Sintel (2010).en.srt")
	writeTo(t, share, "kids/Pioneer One/Pioneer One S01E01-E02.mkv")
	f.scanned(t, "films")
	f.scanned(t, "kids")
	before := rows(t, f.st)
	for _, id := range []string{"films", "kids"} {
		if job, files := f.scanned(t, id); files != "" || *job.ItemsInserted != 0 {
			t.Errorf("a second scan of %s made %d titles and lists\n%s", id, *job.ItemsInserted, files)
		}
	}
	if after := rows(t, f.st); after != before {
		t.Errorf("a scan of unchanged files wrote rows:\n%s\nbefore\n%s", after, before)
	}

	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET filemodifiedat = NULL`)
	var at time.Time
	stamp := func() time.Time {
		t.Helper()
		if err := f.st.Pool().QueryRow(context.Background(), `SELECT max(modifiedat) FROM com_nalet_katalog_items`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	was := stamp()
	if _, files := f.scanned(t, "films"); files != "" || !stamp().Equal(was) {
		t.Errorf("the first scan of a file from before lists %q, or marks its title", files)
	}
	info, err := os.Stat(filepath.Join(dir, sintel))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT filemodifiedat FROM com_nalet_katalog_playbackassets WHERE path = $1`,
		filepath.Join(dir, sintel)).Scan(&at); err != nil || !at.Equal(info.ModTime().Truncate(time.Microsecond)) {
		t.Errorf("its time is kept as %s, it is %s: %v", at, info.ModTime(), err)
	}
	before = rows(t, f.st)
	if f.scanned(t, "films"); rows(t, f.st) != before {
		t.Error("the scan after it wrote rows")
	}
}

// A file of another size or time is changed: listed, and recorded. Its title is
// not, and is not processed again.
func TestLC6AChangedFile(t *testing.T) {
	f, dir := films(t, sintel, bunny, steel)
	f.scanned(t, "films")
	titles := func() string {
		var s string
		if err := f.st.Pool().QueryRow(context.Background(), `SELECT string_agg(i.xmin::text || i.title, ' ' ORDER BY i.id) || (SELECT
			string_agg(xmin::text, ' ' ORDER BY id) FROM com_nalet_katalog_itemprocessingsteps) FROM com_nalet_katalog_items i`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := titles()
	if err := os.WriteFile(filepath.Join(dir, sintel), []byte(strings.Repeat("x", 4711)), 0o644); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, bunny), at, at); err != nil {
		t.Fatal(err)
	}
	want := "changed changed media:/films/" + bunny + "\nchanged changed media:/films/" + sintel
	job, files := f.scanned(t, "films")
	if files != want || *job.Changed != 2 || *job.Added+*job.Gone+*job.PassedOver != 0 || *job.FilesSeen != 3 {
		t.Errorf("the scan counts %d changed of %d and lists\n%s", *job.Changed, *job.FilesSeen, files)
	}
	if titles() != before {
		t.Error("the titles or their steps were written")
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE sizebytes = 4711`); n != 1 {
		t.Error("the new size is not kept")
	}
	if _, files := f.scanned(t, "films"); files != "" {
		t.Errorf("the next scan lists\n%s", files)
	}
}

// A title whose file is gone is marked, once, and stays, with all it has; when
// the file is back it loses the mark.
func TestLC6AFileThatIsGoneAndBack(t *testing.T) {
	f, dir := films(t, sintel, bunny)
	writeTo(t, dir, "Sintel (2010)/Sintel (2010).en.srt")
	f.scanned(t, "films")
	count := func() int {
		return storetest.Count(t, f.st, `SELECT (SELECT count(*) FROM com_nalet_katalog_items) * 100
			+ (SELECT count(*) FROM com_nalet_katalog_playbackassets) * 10 + (SELECT count(*) FROM com_nalet_katalog_subtitleassets)`)
	}
	before, away := count(), t.TempDir()+"/s"
	if err := os.Rename(filepath.Join(dir, "Sintel (2010)"), away); err != nil {
		t.Fatal(err)
	}
	job, files := f.scanned(t, "films")
	if files != "gone gone media:/films/"+sintel || *job.Gone != 1 || missing(t, f.st, dir) != sintel || count() != before {
		t.Errorf("the scan lists\n%s\nmarks %q, and %d rows are %d", files, missing(t, f.st, dir), before, count())
	}
	if _, files := f.scanned(t, "films"); files != "" || missing(t, f.st, dir) != sintel {
		t.Errorf("the next scan lists it again:\n%s", files)
	}
	if n, err := f.st.TitlesMissing(context.Background(), "films"); err != nil || n != 1 {
		t.Errorf("%d titles of the library are missing, %v", n, err)
	}
	if err := os.Rename(away, filepath.Join(dir, "Sintel (2010)")); err != nil {
		t.Fatal(err)
	}
	if _, files := f.scanned(t, "films"); files != "changed back media:/films/"+sintel || missing(t, f.st, dir) != "" {
		t.Errorf("once it is back the scan lists\n%s\nand %q is marked", files, missing(t, f.st, dir))
	}
	if _, files := f.scanned(t, "films"); files != "" {
		t.Errorf("the scan after lists\n%s", files)
	}
}

// In a folder whose disk is away nothing is gone: it is not there, it is empty,
// it can't be read, its link leads nowhere, its volume is not mounted. The scan
// lists the folder. A disk mounted further down that is away hides no title
// either, and the others in the folder that are gone are.
func TestLC6NothingIsGoneInAFolderThatIsAway(t *testing.T) {
	const at = "archive:/films"
	for what, c := range map[string]struct {
		away  func(f *legacy, dir string) error
		files string
	}{
		"not there": {func(_ *legacy, dir string) error { return os.Rename(dir, dir+"-away") }, "passed folder-unavailable " + at},
		"empty": {func(_ *legacy, dir string) error {
			if err := os.Rename(dir, dir+"-away"); err != nil {
				return err
			}
			return os.Mkdir(dir, 0o755)
		}, "passed folder-unavailable " + at},
		"not readable": {func(_ *legacy, dir string) error { return os.Chmod(dir, 0) }, "passed folder-unavailable " + at},
		"a link to nowhere": {func(_ *legacy, dir string) error {
			if err := os.Rename(dir, dir+"-away"); err != nil {
				return err
			}
			return os.Symlink(dir+"-nowhere", dir)
		}, "passed folder-unavailable " + at},
		"a volume that is not mounted": {func(f *legacy, _ string) error {
			delete(f.s.cfg.LibraryVolumes, "archive")
			return nil
		}, "passed folder-unavailable " + at},
		"a disk further down": {func(_ *legacy, dir string) error {
			if err := os.Remove(filepath.Join(dir, sintel)); err != nil {
				return err
			}
			return os.RemoveAll(filepath.Join(dir, "Big Buck Bunny (2008)"))
		}, "gone gone " + at + "/" + bunny + "\npassed folder-unavailable " + at + "/Sintel (2010)"},
		"a folder further down that can't be read": {func(_ *legacy, dir string) error {
			return os.Chmod(filepath.Join(dir, "Sintel (2010)"), 0)
		}, "passed folder-unavailable " + at + "/Sintel (2010)"},
	} {
		t.Run(what, func(t *testing.T) {
			f := newShare(t, storetest.Open(t))
			archive := addVolume(t, f, "archive")
			addFolderOn(t, f, "f", "films", "movies", "archive", "/films")
			dir := filepath.Join(archive, "films")
			for _, n := range []string{sintel, bunny, steel} {
				writeTo(t, dir, n)
			}
			f.scanned(t, "films")
			t.Cleanup(func() {
				_ = os.Chmod(dir, 0o755)
				_ = os.Chmod(filepath.Join(dir, "Sintel (2010)"), 0o755)
			})
			if err := c.away(f, dir); err != nil {
				t.Fatal(err)
			}
			job, files := f.scanned(t, "films")
			gone := ""
			if strings.HasPrefix(c.files, "gone") {
				gone = bunny
			}
			if files != c.files || missing(t, f.st, dir) != gone || job.Status != "done" {
				t.Errorf("the scan (%s) marks %q and lists\n%s\nwant\n%s", job.Status, missing(t, f.st, dir), files, c.files)
			}
		})
	}
}

// The default folder that is away hides no title of a first library.
func TestLC6NothingIsGoneInADefaultFolderThatIsAway(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	f.write(t, sintel)
	f.scan(t)
	f.scanned(t, "movies")
	if err := os.Rename(f.root, f.root+"-away"); err != nil {
		t.Fatal(err)
	}
	for _, what := range []string{"not there", "empty"} {
		if _, files := f.scanned(t, "movies"); files != "passed folder-unavailable "+f.root || missing(t, f.st, f.root) != "" {
			t.Errorf("%s: the scan marks %q and lists\n%s", what, missing(t, f.st, f.root), files)
		}
		if what == "not there" {
			if err := os.Mkdir(f.root, 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// A disk that goes away while the scan looks for the files that are gone hides
// none, also when it is back at the second look, and when its empty folder is
// there in its place.
func TestLC6ADiskThatGoesAwayDuringTheScan(t *testing.T) {
	for what, c := range map[string]func(look int, dir string) error{
		"before the first look": func(look int, dir string) error {
			if look == 1 {
				return os.Rename(dir, dir+"-away")
			}
			return nil
		},
		"before the second look": func(look int, dir string) error {
			if look == 2 {
				return os.Rename(dir, dir+"-away")
			}
			return nil
		},
		"for its empty folder": func(look int, dir string) error {
			if look == 1 {
				if err := os.Rename(dir, dir+"-away"); err != nil {
					return err
				}
				return os.Mkdir(dir, 0o755)
			}
			return nil
		},
		"for another disk": func(look int, dir string) error {
			if look == 1 {
				if err := os.Rename(dir, dir+"-away"); err != nil {
					return err
				}
				return os.MkdirAll(dir+"/lost+found", 0o755)
			}
			return nil
		},
	} {
		t.Run(what, func(t *testing.T) {
			f, dir := films(t, sintel, bunny)
			f.scanned(t, "films")
			// One is gone in truth: it is not marked either, as nothing is told.
			if err := os.RemoveAll(filepath.Join(dir, "Sintel (2010)")); err != nil {
				t.Fatal(err)
			}
			look := 0
			f.s.looking = func() {
				look++
				if err := c(look, dir); err != nil {
					t.Error(err)
				}
			}
			_, files := f.scanned(t, "films")
			if files != "passed folder-unavailable media:/films" || missing(t, f.st, dir) != "" {
				t.Errorf("the scan marks %q and lists\n%s", missing(t, f.st, dir), files)
			}
		})
	}
}

// A scan of one library marks none of another's, nor a title of its own whose
// file lies in another library's folder; one of every folder (a catalog without
// the migration) marks none.
func TestLC6AScanMarksItsOwnLibraryAlone(t *testing.T) {
	f, dir := films(t, sintel, bunny)
	addFolder(t, f.st, "short", "movies", "/films/short")
	writeTo(t, dir, "short/Caminandes (2013).mkv")
	writeTo(t, dir, "short/Agent 327 (2017).mkv")
	writeTo(t, dir, "short/Spring (2019).mkv")
	f.scanned(t, "films")
	f.scanned(t, "short")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET library_id = 'films' WHERE title LIKE 'Agent%'`)
	for _, n := range []string{"short/Caminandes (2013).mkv", "short/Agent 327 (2017).mkv"} {
		if err := os.Remove(filepath.Join(dir, n)); err != nil {
			t.Fatal(err)
		}
	}
	f.scan(t)
	if _, files := f.scanned(t, "films"); files != "" || missing(t, f.st, dir) != "" {
		t.Errorf("a scan of films marks %q and lists\n%s", missing(t, f.st, dir), files)
	}
	if _, files := f.scanned(t, "short"); files != "gone gone media:/films/short/Caminandes (2013).mkv" {
		t.Errorf("a scan of short lists\n%s", files)
	}
}

// By default a new file that changed within the last minute is passed over as
// still changing, and none that is older. scan.settle says how long, and one that
// is none is not taken for 0.
func TestLC6ANewFileThatIsStillChanging(t *testing.T) {
	f, dir := films(t, sintel, bunny)
	f.s.settleMost = 20 * time.Millisecond
	at := time.Now().Add(-61 * time.Second)
	if err := os.Chtimes(filepath.Join(dir, bunny), at, at); err != nil {
		t.Fatal(err)
	}
	want := "added added media:/films/" + bunny + "\npassed still-changing media:/films/" + sintel
	said := logged(t)
	for _, set := range []string{"", "soon", "soon", "2h", "2h"} {
		storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_settings WHERE key = 'scan.settle'`)
		if set != "" {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s', 'scan.settle', $1)`, set)
		}
		job, files := f.scanned(t, "films")
		if files != want || *job.PassedOver != 1 {
			t.Errorf("with scan.settle %q the scan lists\n%s\nwant\n%s", set, files, want)
		}
		want = "passed still-changing media:/films/" + sintel
	}
	if lines := linesOf(said, "scan.settle is"); len(lines) != 2 { // each value once
		t.Errorf("the log says\n%s", strings.Join(lines, "\n"))
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = '0'`)
	if _, files := f.scanned(t, "films"); files != "added added media:/films/"+sintel {
		t.Errorf("with scan.settle 0 the scan lists\n%s", files)
	}
}

// A new file that settles within the scan is taken in by it, one whose time is
// in the future too; one that grows is left.
func TestLC6TheSecondLookAtANewFile(t *testing.T) {
	f, dir := films(t, sintel, bunny, steel)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = '1500ms' WHERE key = 'scan.settle'`)
	later := time.Now().Add(24 * time.Hour)
	if err := os.Chtimes(filepath.Join(dir, steel), later, later); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := os.Chtimes(filepath.Join(dir, sintel), now, now); err != nil {
		t.Fatal(err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(20 * time.Millisecond):
				w, err := os.OpenFile(filepath.Join(dir, bunny), os.O_APPEND|os.O_WRONLY, 0o644)
				if err != nil {
					t.Error(err)
					return
				}
				_, _ = w.WriteString("more")
				w.Close()
			}
		}
	}()
	job, files := f.scanned(t, "films")
	close(stop)
	<-stopped
	want := "passed still-changing media:/films/" + bunny + "\nadded added media:/films/" + sintel + "\nadded added media:/films/" + steel
	if files != want || *job.FilesSeen != 3 {
		t.Errorf("the scan met %d and lists\n%s\nwant\n%s", *job.FilesSeen, files, want)
	}
}

// Each file that is passed over says why, in the specification's words.
func TestLC6WhyAFileIsPassedOver(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	addFolder(t, f.st, "kids", "shows", "/kids")
	dir := filepath.Join(filepath.Dir(f.root), "kids")
	writeTo(t, dir, "Pioneer One/Pioneer One S01E01.mkv")
	writeTo(t, dir, "Pioneer One/Special.mkv")
	writeTo(t, dir, "Pioneer One/Pioneer One S01E03.iso")
	secret := writeTo(t, dir, "Pioneer One/Pioneer One S01E04.mkv")
	if err := os.Chmod(secret, 0); err != nil {
		t.Fatal(err)
	}
	if f, err := os.Open(secret); err == nil {
		f.Close()
		t.Skip("whoever runs the test may read every file")
	}
	known := writeTo(t, dir, "Pioneer One/Pioneer One S01E05.mkv")
	job, _ := f.scanned(t, "kids")
	if err := os.Remove(known); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(known+"-nowhere", known); err != nil {
		t.Fatal(err)
	}
	job, _ = f.scanned(t, "kids")
	files, _, err := f.st.ScanFiles(context.Background(), store.ScanFileFilter{Scan: job.ID})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range files {
		got = append(got, x.Kind+" "+filepath.Base(x.Path)+": "+*x.Reason)
	}
	want := []string{
		"disc-image Pioneer One S01E03.iso: This is a disc image. Convert it to a single video file.",
		"unreadable Pioneer One S01E04.mkv: The file can't be read. Check who may read it.",
		"unreadable Pioneer One S01E05.mkv: The file can't be read. Check who may read it.",
		"no-episode-number Special.mkv: The file's name numbers no episode. Name it like “Pioneer One S01E02”.",
	}
	if want[0] = strings.Replace(want[0], "disc-image", model.ScanNoteUnsupported, 1); !slices.Equal(got, want) {
		t.Errorf("the scan lists\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if m := missing(t, f.st, dir); m != "" {
		t.Errorf("a file whose link leads nowhere is marked gone: %s", m)
	}
}

// triggerScan starts a scan of every library, answers that of the first by
// name, and starts none that runs. Without a library it makes the first ones, and
// answers the scan that does, which takes the song in; each is scanned.
func TestLC6TriggerScansEveryLibrary(t *testing.T) {
	ctx := context.Background()
	f := newShare(t, storetest.Open(t))
	f.write(t, sintel)
	f.write(t, "series/Pioneer One/Pioneer.One.S01E01.mkv")
	f.write(t, "a song.mp3")
	scans := func() string {
		var s string
		if err := f.st.Pool().QueryRow(ctx, `SELECT string_agg(COALESCE(library_id, '-') || ' ' || status || ' ' || added || ' ' || startedby, E'\n'
			ORDER BY startedat, library_id) FROM com_nalet_katalog_scanjobs`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return inOrder(s)
	}
	trigger := func() string {
		t.Helper()
		id, err := f.s.Trigger(ctx, "nfs", model.ScanByService)
		if err != nil {
			t.Fatal(err)
		}
		job := ended(t, f.st, id)
		f.s.running.Wait()
		if job.LibraryID == nil {
			return "-"
		}
		return *job.LibraryID
	}
	if of := trigger(); of != "-" || scans() != inOrder("- done 1 the platform\nmovies done 1 the platform\nshows done 1 the platform") {
		t.Errorf("without a library it answers the scan of %s, and\n%s", of, scans())
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_scanjobs`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('a', 'Animation', 'movies')`)
	if of := trigger(); of != "a" || scans() != inOrder("a done 0 the platform\nmovies done 0 the platform\nshows done 0 the platform") {
		t.Errorf("it answers the scan of %s, and\n%s", of, scans())
	}
	var newest string
	if err := f.st.Pool().QueryRow(ctx, `SELECT library_id FROM com_nalet_katalog_scanjobs ORDER BY startedat DESC LIMIT 1`).Scan(&newest); err != nil || newest != "a" {
		t.Errorf("the newest scan is of %s, want the one answered: %v", newest, err)
	}
	if _, err := f.s.Trigger(ctx, "smb", model.ScanByService); err == nil {
		t.Error("a scan of another source starts")
	}
}

// A library that is given a folder while its scan runs is scanned again once
// that ends, as the scan asked for then was answered with it.
func TestLC6AFolderGivenDuringAScan(t *testing.T) {
	f, _ := films(t, sintel)
	h := hold(f.s)
	id, err := f.s.TriggerLibrary(context.Background(), "films", model.ScanByService)
	if err != nil {
		t.Fatal(err)
	}
	h.wait(t)
	writeTo(t, filepath.Dir(f.root), "more/"+bunny)
	addFolder(t, f.st, "films", "movies", "/more")
	if again, err := f.s.TriggerLibrary(context.Background(), "films", model.ScanByFolder); err != nil || again != id {
		t.Fatalf("asked for while it runs: %s, %v", again, err)
	}
	close(h.on)
	f.s.running.Wait()
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status = 'done' AND trigger = 'folder' AND added = 1`); n != 1 {
		t.Error("the folder given during the scan was not scanned")
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`); n != 2 {
		t.Errorf("%d scans, want 2", n)
	}
}

// A scan lists maxListed files and counts the others; what can't be written
// is held up to a limit, and the scan goes on.
func TestLC6AScanListsSoManyFiles(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	job, _, err := st.StartLibraryScan(ctx, "films", model.ScanByService, "h/1")
	if err != nil {
		t.Fatal(err)
	}
	r := &recorder{st: st, job: job.ID, lost: func() { t.Error("lost") }}
	most := 0
	for i := range maxListed + 700 {
		r.add(ctx, store.ScanFile{Path: fmt.Sprintf("f%06d", i), Outcome: model.ScanPassed, Kind: model.ScanUnreadable})
		most = max(most, len(r.files))
	}
	r.flush(ctx)
	if most >= 2*listBatch {
		t.Errorf("%d files were held at a time", most)
	}
	got, err := st.GetScanJob(ctx, job.ID)
	if err != nil || *got.PassedOver != maxListed+700 || *got.Unlisted != 700 {
		t.Errorf("the scan counts %d, %d not listed, %v", *got.PassedOver, *got.Unlisted, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanfiles`); n != maxListed {
		t.Errorf("%d are listed", n)
	}

	over, cancel := context.WithCancel(ctx)
	cancel()
	r = &recorder{st: st, job: job.ID, lost: func() { t.Error("lost") }}
	for range heldBack + 100 {
		r.add(over, store.ScanFile{Path: "f", Outcome: model.ScanAdded, Kind: model.ScanAdded})
	}
	if len(r.files) != heldBack || r.counts.Unlisted != 100 {
		t.Errorf("%d are held while nothing can be written, %d are not listed", len(r.files), r.counts.Unlisted)
	}
}

// Without migration 066 a scan takes the files in as before, and a library's
// job is one like any other.
func TestLC6AScanWithoutTheMigration(t *testing.T) {
	ctx := context.Background()
	st := storetest.OpenBeforeLibraries(t)
	if err := st.EnsureLibraries(ctx); err != nil {
		t.Fatal(err)
	}
	f := newShare(t, st)
	addFolder(t, st, "films", "movies", "/films")
	dir := filepath.Join(filepath.Dir(f.root), "films")
	writeTo(t, dir, sintel)
	f.write(t, bunny)
	for _, trigger := range []func() (string, error){
		func() (string, error) { return f.s.TriggerLibrary(ctx, "films", model.ScanByFolder) },
		func() (string, error) { return f.s.Trigger(ctx, "nfs", model.ScanByService) },
	} {
		id, err := trigger()
		if err != nil {
			t.Fatal(err)
		}
		if job := ended(t, st, id); job.Status != "done" || *job.ItemsInserted != 1 {
			t.Errorf("the scan %s, %d made", job.Status, *job.ItemsInserted)
		}
	}
	if ok, err := st.LibraryScansReady(ctx); ok || err != nil {
		t.Errorf("the catalog has the migration: %v %v", ok, err)
	}
}

// scan.settle is a duration from 0 to 1 hour, 60 seconds without one.
func TestLC6ScanSettle(t *testing.T) {
	st := storetest.Open(t)
	s := newLegacy(t, st).s
	for set, want := range map[string]time.Duration{"0": 0, "90s": 90 * time.Second, "1h": time.Hour, "": library.DefaultScanSettle,
		"61m": library.DefaultScanSettle, "-1s": library.DefaultScanSettle} {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_settings SET valuetext = $1 WHERE key = 'scan.settle'`, set)
		if got := s.settleOf(context.Background(), s.st.Pool()); got != want {
			t.Errorf("scan.settle %q is %s, want %s", set, got, want)
		}
	}
	if library.DefaultScanSettle != time.Minute {
		t.Errorf("the default is %s", library.DefaultScanSettle)
	}
}
