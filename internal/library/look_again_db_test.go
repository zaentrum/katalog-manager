package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A look whose first question failed after its rows were read, or while they
// were read again, still sees every row the next time it is asked.
func TestALookThatFailedIsAskedAgainInFull(t *testing.T) {
	ctx := context.Background()
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	by := l.link(file, "m/by.mkv")
	for name, c := range map[string]struct {
		asked      bool
		breaks, ok string
	}{
		"the folders, at the first look": {false, `ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN path TO y`,
			`ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN y TO path`},
		"the rows, at a later look": {true, `ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN sourcepath TO y`,
			`ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN y TO sourcepath`},
	} {
		t.Run(name, func(t *testing.T) {
			storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_playbackassets`)
			look := l.look()
			g := Going{Path: file, Real: file}
			if c.asked {
				if h := look.Ask(ctx, l.st.Pool(), g)[0]; h.Why != "" {
					t.Fatal(h)
				}
			}
			l.has("a", by)
			storetest.Exec(t, l.st, c.breaks)
			h := look.Ask(ctx, l.st.Pool(), g)[0]
			storetest.Exec(t, l.st, c.ok)
			if h.Unread == nil {
				t.Fatalf("not refused: %+v", h)
			}
			if got, h := l.deletes(look, file); got != "held" {
				t.Errorf("%s (%s); want held", got, h.Why)
			}
		})
	}
}

// A path that led nowhere as a look failed is followed again by the next, though
// its row is as it was.
func TestAPathThatLedNowhereAsALookFailedIsFollowedAgain(t *testing.T) {
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	l.has("a", l.dir+"/m/a/by.mkv")
	look := l.look()
	storetest.Exec(t, l.st, `ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN path TO y`)
	h := look.Ask(context.Background(), l.st.Pool(), Going{Path: file, Real: file})[0]
	storetest.Exec(t, l.st, `ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN y TO path`)
	if h.Unread == nil {
		t.Fatalf("not refused: %+v", h)
	}
	l.link(file, "m/a/by.mkv")
	if got, h := l.deletes(look, file); got != "held" {
		t.Errorf("%s (%s); want held", got, h.Why)
	}
}

// A path that led nowhere at the first look, and leads to the file once its row
// is written again, holds the file.
func TestAPathThatLedNowhereIsFollowedAgain(t *testing.T) {
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	l.has("a", l.dir+"/m/a/by.mkv")
	look := l.look()
	if h := look.Ask(context.Background(), l.st.Pool(), Going{Path: file, Real: file})[0]; h.Why != "" {
		t.Fatal(h)
	}
	l.link(file, "m/a/by.mkv")
	storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_playbackassets SET path = path`)
	if got, h := l.deletes(look, file); got != "held" {
		t.Errorf("%s (%s); want held", got, h.Why)
	}
}

// An original found where the packager has it answers for itself alone: not for
// another one of its title, nor for one of another title.
func TestAnOriginalThatWasMovedAnswersForItselfAlone(t *testing.T) {
	ctx := context.Background()
	for name, item := range map[string]string{"of its title": rtOther, "of another title": "other"} {
		t.Run(name, func(t *testing.T) {
			l := newLooking(t)
			storetest.AddItem(t, l.st, rtOther, "movie", "Moved", "")
			pl, err := PlaceOf(ctx, l.st.Pool(), rtOther)
			if err != nil {
				t.Fatal(err)
			}
			l.mkdir("m/arrived")
			l.mkdir("m/empty")
			at := filepath.Join(PathsOf(l.cfg).ItemDir(pl), "versions", "77777777-0000-4000-8000-000000000077", "original.mkv")
			librarytest.Write(t, at, []byte("the film that was moved"))
			size, qh1, err := QH1(at)
			if err != nil {
				t.Fatal(err)
			}
			insert := `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, qh1, state)
				VALUES ($1, $2, 'x', $3, $4, $5, 'present')`
			storetest.Exec(t, l.st, insert, "s1", rtOther, l.dir+"/m/arrived/x.mkv", size, qh1)
			storetest.Exec(t, l.st, insert, "s2", item, l.dir+"/m/empty/x.mkv", size+1, nil)
			if got, h := l.deletes(l.look(), l.file("m/a/x.mkv")); got != "untold" {
				t.Errorf("%s (%s); want untold", got, h.Why)
			}
		})
	}
}

// A subtitle's file is not deleted while its title is locked: an attachment of
// the same subtitle has written its file by then, and its row not yet.
func TestAnAttachedSubtitlesFileWaitsForItsTitle(t *testing.T) {
	ctx := context.Background()
	l := newLooking(t)
	path := l.file("lib/movies/ot/other/subs/a.srt")
	tx, err := l.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := LockItem(ctx, tx, "other"); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	why := deleteAttached(short, l.st.Pool(), l.cfg, "other", path)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("it went while its title was locked: %v (%s)", err, why)
	}
}

// A folder that goes with all that is in it stays while it cannot be told whether
// a file in it is another title's: here one of the file's number and size on what
// may be the same disk, mounted twice.
func TestAFolderStaysForAFileOfWhichItCannotBeTold(t *testing.T) {
	ctx := context.Background()
	l := newLooking(t)
	file := l.file("m/goes/x.mkv")
	twice := l.file("m/twice/x.mkv")
	l.has("a", twice)
	dir := Going{Path: filepath.Dir(file), Real: filepath.Dir(file)}
	look := l.look()
	if in, h := look.In(ctx, l.st.Pool(), dir); h.Why != "" {
		t.Fatalf("%s: %+v", in, h)
	}
	fi, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	key, err := keyOf(file, fi)
	if err != nil {
		t.Fatal(err)
	}
	key.dev++
	look.keep(twice, way{names: []name{{twice, key}}})
	if in, h := look.In(ctx, l.st.Pool(), dir); in != file || h.By == nil || h.By.Item != "other" {
		t.Errorf("%q: %+v; want %s kept", in, h, file)
	}
}

// What is in the way of a file is said of each path once, with what puts it
// right, and that there are others when not all were asked.
func TestWhatIsInTheWayOfAFile(t *testing.T) {
	ctx := context.Background()
	l := newLooking(t)
	l.cfg.Share = l.dir
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows')`)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f', 'kids', 'media', 'm/disk/kids')`)
	file := l.file("m/a/x.mkv")
	l.file("m/disk/beside.mkv")
	l.mkdir("m/empty")
	want := map[string]string{
		l.dir + "/m/disk/kids/x.mkv":                     fixMount,
		l.dir + "/m/empty/x.mkv":                         fixEmpty,
		"/no-such-folder/x.mkv":                          fixGone,
		l.link(l.dir+"/m/none/x.mkv", "m/into-none.mkv"): fixGone,
		l.link("circle.mkv", "m/circle.mkv"):             fixUnread,
	}
	for path := range want {
		l.has(filepath.Base(filepath.Dir(path))+filepath.Base(path), path)
	}
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		VALUES ('s', 'other', 'x', $1, 4, 'present')`, l.dir+"/m/empty/x.mkv")
	look := l.look()
	g := Going{Path: file, Real: file}
	if h := look.Ask(ctx, l.st.Pool(), g)[0]; h.Untold == nil {
		t.Fatalf("%+v", h)
	}
	rows, all, err := look.Untold(ctx, l.st.Pool(), g)
	if err != nil || !all || len(rows) != len(want) {
		t.Errorf("%+v, all: %v, %v; want %d", rows, all, err, len(want))
	}
	for _, u := range rows {
		if got := Remedy(u.Why); got != want[u.Path] {
			t.Errorf("%s: %v: %q; want %q", u.Path, u.Why, got, want[u.Path])
		}
	}

	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path)
		SELECT 'n' || n, 'other', $1 || n FROM generate_series(1, $2::int) n`, l.dir+"/m/empty/", atATime)
	look = l.look()
	look.Ask(ctx, l.st.Pool(), g)
	if rows, all, err := look.Untold(ctx, l.st.Pool(), g); err != nil || all || len(rows) < 100 || len(rows) > atATime {
		t.Errorf("%d rows, all: %v, %v", len(rows), all, err)
	}
}

// An event that says that an original is deleted, and cannot be taken back once
// the original stays, is said to be there still, and is taken back by a later
// pass.
func TestAnEventThatCannotBeTakenBackIsSaid(t *testing.T) {
	f := newRetireFixture(t)
	f.recorded(t)
	f.otherAt(t, f.original)
	events, err := os.ReadDir(filepath.Join(f.itemDir, "events"))
	if err != nil || len(events) != 1 {
		t.Fatalf("%d events, %v", len(events), err)
	}
	dir := filepath.Join(f.itemDir, "events", events[0].Name())
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if os.WriteFile(filepath.Join(dir, "probe"), nil, 0o644) == nil {
		t.Skip("whoever runs this writes in any folder")
	}
	f.passKeeping(t)
	var said string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(error, '') FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 AND step = 'retire'`, rtFilm).Scan(&said); err != nil {
		t.Fatal(err)
	}
	if s := f.source(t, rtSource); s.State != SourceRetiring || !exists(f.original) || !strings.Contains(said, "its event could not be taken back") {
		t.Errorf("its source is %s; the original is there: %v; its step says %q", s.State, exists(f.original), said)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f.passKeeping(t)
	if s := f.source(t, rtSource); s.State != SourcePresent || f.events(t) != 0 || !exists(f.original) {
		t.Errorf("a later pass: its source is %s, %d events", s.State, f.events(t))
	}
}
