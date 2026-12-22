package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// looking is a catalog with the title "other", and a folder of its files.
type looking struct {
	t   *testing.T
	st  *store.Store
	dir string // the folder, its links followed
	cfg config.Config
}

func newLooking(t *testing.T) *looking {
	t.Helper()
	l := &looking{t: t, st: storetest.Open(t)}
	storetest.AddItem(t, l.st, "other", "movie", "Other", "")
	l.in(t)
	return l
}

// in gives it an empty folder.
func (l *looking) in(t *testing.T) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	l.t, l.dir = t, dir
	l.cfg = config.Config{LibraryRoot: dir + "/lib", PackagesRoot: dir + "/packages", NFSRoot: dir + "/m"}
}

// file writes the file at rel.
func (l *looking) file(rel string) string {
	l.t.Helper()
	librarytest.Write(l.t, l.dir+"/"+rel, []byte("film"))
	return l.dir + "/" + rel
}

func (l *looking) link(to, rel string) string {
	l.t.Helper()
	at := l.dir + "/" + rel
	if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
		l.t.Fatal(err)
	}
	if err := os.Symlink(to, at); err != nil {
		l.t.Fatal(err)
	}
	return at
}

func (l *looking) mkdir(rel string) {
	l.t.Helper()
	if err := os.MkdirAll(l.dir+"/"+rel, 0o755); err != nil {
		l.t.Fatal(err)
	}
}

// has gives the other title the file at path, by the row id.
func (l *looking) has(id, path string) {
	l.t.Helper()
	storetest.Exec(l.t, l.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ($1, 'other', $2)`, id, path)
}

func (l *looking) look() *Look {
	l.t.Helper()
	look, err := LookOf(context.Background(), l.st.Pool(), l.cfg)
	if err != nil {
		l.t.Fatal(err)
	}
	return look
}

// deletes has look delete the file at path, and says what became of it: "goes",
// "held" by a row or "untold".
func (l *looking) deletes(look *Look, path string) (string, Hold) {
	l.t.Helper()
	g, err := GoingAt(path, nil)
	if err != nil {
		l.t.Fatal(err)
	}
	removed := false
	h, err := look.Delete(context.Background(), l.st.Pool(), g, func() error { removed = true; return nil })
	if err != nil {
		l.t.Fatal(err)
	}
	if removed != (h.Why == "") {
		l.t.Errorf("it went: %v; %+v", removed, h)
	}
	switch {
	case h.By != nil:
		return "held", h
	case h.Why != "":
		return "untold", h
	}
	return "goes", h
}

// What the path of another title's row leads to is told, whatever links, dots,
// slashes and names it goes by; what cannot be told is said to be so.
func TestWhereThePathOfARowLeads(t *testing.T) {
	l := newLooking(t)
	for name, c := range map[string]struct {
		// lay makes the files, and answers the one that goes and the row's path
		lay  func(l *looking) (goes, row string)
		want string
	}{
		"a link at the first folder": {func(l *looking) (string, string) {
			g := l.file("m/a/b/c/x.mkv")
			return g, l.link(l.dir+"/m/a", "m/la") + "/b/c/x.mkv"
		}, "held"},
		"a link in the middle": {func(l *looking) (string, string) {
			g := l.file("m/a/b/c/x.mkv")
			return g, l.link("b", "m/a/lb") + "/c/x.mkv"
		}, "held"},
		"a link to a link into a linked folder": {func(l *looking) (string, string) {
			g := l.file("m/a/b/x.mkv")
			l.link("a", "m/la")
			l.link("../la/b/x.mkv", "m/z/one.mkv")
			return g, l.link("one.mkv", "m/z/two.mkv")
		}, "held"},
		"the link goes, and another leads through it": {func(l *looking) (string, string) {
			g := l.link(l.file("m/a/x.mkv"), "m/l1.mkv")
			return g, l.link("l1.mkv", "m/l2.mkv")
		}, "held"},
		"the link goes, not what it leads to": {func(l *looking) (string, string) {
			to := l.file("m/a/x.mkv")
			return l.link(to, "m/l1.mkv"), to
		}, "goes"},
		"a name of its own in another folder": {func(l *looking) (string, string) {
			g := l.file("m/a/x.mkv")
			l.mkdir("m/b")
			return g, second(l, g, "m/b/y.mkv")
		}, "goes"},
		"a name of its own beside it": {func(l *looking) (string, string) {
			g := l.file("m/a/x.mkv")
			return g, second(l, g, "m/a/y.mkv")
		}, "goes"},
		"a link to the name that goes, of two": {func(l *looking) (string, string) {
			g := l.file("m/a/x.mkv")
			second(l, g, "m/a/y.mkv")
			return g, l.link(g, "m/l.mkv")
		}, "held"},
		"two dots after a linked folder": {func(l *looking) (string, string) {
			g := l.file("m/a/x.mkv")
			l.mkdir("m/a/sub")
			return g, l.link(l.dir+"/m/a/sub", "m/ls") + "/../x.mkv"
		}, "held"},
		"slashes and dots": {func(l *looking) (string, string) {
			return l.file("m/a/x.mkv"), l.dir + "//m/./a//x.mkv"
		}, "held"},
		"a slash at the end": {func(l *looking) (string, string) {
			g := l.file("m/a/x.mkv")
			return g, g + "/"
		}, "held"},
		"a slash at the end of a link": {func(l *looking) (string, string) {
			g := l.file("m/a/x.mkv")
			return g, l.link(g, "m/l.mkv") + "/"
		}, "held"},
		"a folder that may not be read": {func(l *looking) (string, string) {
			shut(l, l.file("m/shut/in/x.mkv"), 0)
			return l.file("m/a/x.mkv"), l.dir + "/m/shut/in/x.mkv"
		}, "untold"},
		"a file gone from a folder that may not be listed": {func(l *looking) (string, string) {
			shut(l, l.file("m/shut/in.mkv"), 0o111)
			return l.file("m/a/x.mkv"), l.dir + "/m/shut/x.mkv"
		}, "untold"},
		"a file gone from an empty folder": {func(l *looking) (string, string) {
			l.mkdir("m/empty")
			return l.file("m/a/x.mkv"), l.dir + "/m/empty/x.mkv"
		}, "untold"},
		"a file gone from a folder with others": {func(l *looking) (string, string) {
			return l.file("m/a/x.mkv"), l.dir + "/m/a/gone.mkv"
		}, "goes"},
		"a link to a file that is gone": {func(l *looking) (string, string) {
			return l.file("m/a/x.mkv"), l.link(l.dir+"/m/a/gone.mkv", "m/l.mkv")
		}, "goes"},
		"a file gone from no folder of the catalog": {func(l *looking) (string, string) {
			return l.file("m/a/x.mkv"), "/no/such/disk/x.mkv"
		}, "untold"},
		"no path": {func(l *looking) (string, string) { return l.file("m/a/x.mkv"), "" }, "goes"},
		"a name too long": {func(l *looking) (string, string) {
			return l.file("m/a/x.mkv"), l.dir + "/m/a/" + strings.Repeat("n", 300)
		}, "untold"},
		"a file for a folder": {func(l *looking) (string, string) { return l.file("m/a/x.mkv"), l.file("m/a/file") + "/x.mkv" }, "goes"},
	} {
		t.Run(name, func(t *testing.T) {
			l.in(t)
			goes, row := c.lay(l)
			storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_playbackassets`)
			l.has("a", row)
			if got, h := l.deletes(l.look(), goes); got != c.want {
				t.Errorf("%s (%s); want %s", got, h.Why, c.want)
			}
		})
	}
}

// second gives the file at path another name, a hard link.
func second(l *looking, path, rel string) string {
	l.t.Helper()
	if err := os.Link(path, l.dir+"/"+rel); err != nil {
		l.t.Fatal(err)
	}
	return l.dir + "/" + rel
}

// shut gives the folder of the file at path the mode until the test ends.
func shut(l *looking, path string, mode os.FileMode) {
	l.t.Helper()
	dir := filepath.Dir(path)
	if err := os.Chmod(dir, mode); err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// A catalog that does not answer a question keeps the file, before the first
// look and after it. So does one without the table of the titles' files.
func TestACatalogThatDoesNotAnswerKeepsTheFile(t *testing.T) {
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	for name, c := range map[string][2]string{
		"no titles' files": {`ALTER TABLE com_nalet_katalog_playbackassets RENAME TO x1`, `ALTER TABLE x1 RENAME TO com_nalet_katalog_playbackassets`},
		"no libraries' folders": {`ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN path TO y`,
			`ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN y TO path`},
		"no extras' paths": {`ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN sourcepath TO y`,
			`ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN y TO sourcepath`},
	} {
		for _, asked := range []bool{false, true} {
			look := l.look()
			if h := look.Ask(context.Background(), l.st.Pool(), Going{Path: file, Real: file})[0]; asked && h.Why != "" {
				t.Fatal(h)
			}
			if !asked {
				look = l.look()
			}
			storetest.Exec(t, l.st, c[0])
			if got, h := l.deletes(look, file); got != "untold" || h.Unread == nil {
				t.Errorf("%s, asked before: %v: %s, %+v", name, asked, got, h)
			}
			storetest.Exec(t, l.st, c[1])
		}
	}
}

// counting counts the transactions begun on a pool.
type counting struct {
	*pgxpool.Pool
	begun int
}

func (c *counting) Begin(ctx context.Context) (pgx.Tx, error) {
	c.begun++
	return c.Pool.Begin(ctx)
}

// Only for a lock another has does a deletion wait again: a catalog that answers
// with an error is not asked more often.
func TestADeletionWaitsAgainForALockAlone(t *testing.T) {
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	ctx := context.Background()
	for _, locked := range []bool{true, false} {
		look := l.look()
		look.Tries, look.Wait = 3, 20*time.Millisecond
		g := Going{Path: file, Real: file}
		if h := look.Ask(ctx, l.st.Pool(), g)[0]; h.Why != "" {
			t.Fatal(h)
		}
		want := 1
		if locked {
			tx, err := l.st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `LOCK TABLE com_nalet_katalog_playbackassets IN ROW EXCLUSIVE MODE`); err != nil {
				t.Fatal(err)
			}
			want = 3
			defer func() { _ = tx.Rollback(ctx) }()
			q := &counting{Pool: l.st.Pool()}
			if h, err := look.Delete(ctx, q, g, func() error { return nil }); err != nil || h.Unread == nil || q.begun != want {
				t.Errorf("locked: %+v, %v; asked %d times, want %d", h, err, q.begun, want)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			continue
		}
		storetest.Exec(t, l.st, `ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN sourcepath TO y`)
		q := &counting{Pool: l.st.Pool()}
		if h, err := look.Delete(ctx, q, g, func() error { return nil }); err != nil || h.Unread == nil || q.begun != want {
			t.Errorf("an error: %+v, %v; asked %d times, want %d", h, err, q.begun, want)
		}
	}
}

// Asked again, a look reads what was written since: also by a writer that had
// begun before it looked first, and a row that names another path now. A row that
// is gone, or names another path, holds nothing more.
func TestALookReadsWhatWasWrittenSince(t *testing.T) {
	ctx := context.Background()
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	elsewhere := l.file("m/a/y.mkv")
	by := l.link(file, "m/by.mkv")
	for name, c := range map[string]struct {
		before, since string
		args          []any
		want          string
	}{
		"nothing":                {"", "", nil, "goes"},
		"a row of its path":      {"", `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ('a', 'other', $1)`, []any{file}, "held"},
		"a row of a link to it":  {"", `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path) VALUES ('a', 'other', $1)`, []any{by}, "held"},
		"a row that moves to it": {elsewhere, `UPDATE com_nalet_katalog_playbackassets SET path = $1`, []any{by}, "held"},
		"a row that moves off":   {by, `UPDATE com_nalet_katalog_playbackassets SET path = $1`, []any{elsewhere}, "goes"},
		"a row that goes":        {by, `DELETE FROM com_nalet_katalog_playbackassets WHERE path = $1`, []any{by}, "goes"},
		"a row that goes of what cannot be told": {l.link("circle.mkv", "m/circle.mkv"),
			`DELETE FROM com_nalet_katalog_playbackassets WHERE path = $1`, []any{l.dir + "/m/circle.mkv"}, "goes"},
		"a row that stays": {by, "", nil, "held"},
	} {
		t.Run(name, func(t *testing.T) {
			storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_playbackassets`)
			if c.before != "" {
				l.has("a", c.before)
			}
			tx, err := l.st.Pool().Begin(ctx) // its number is older than those the look sees
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if c.since != "" {
				if _, err := tx.Exec(ctx, c.since, c.args...); err != nil {
					t.Fatal(err)
				}
			}
			storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_items SET title = title WHERE id = 'other'`)
			look := l.look()
			look.Ask(ctx, l.st.Pool(), Going{Path: file, Real: file})
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_items SET title = title WHERE id = 'other'`)
			if got, h := l.deletes(look, file); got != c.want {
				t.Errorf("%s (%s); want %s", got, h.Why, c.want)
			}
		})
	}
}

// An original counts while its title may have it, in whichever state: present,
// superseded or being retired. One removed counts no more, nor a removed extra.
func TestWhichOriginalsAndExtrasHoldAFile(t *testing.T) {
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	by := l.link(file, "m/by.mkv")
	for state, want := range map[string]string{SourcePresent: "held", SourceSuperseded: "held", SourceRetiring: "held", "removed": "goes"} {
		storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_itemsources`)
		storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
			VALUES ('s', 'other', 'x', $1, 4, $2)`, by, state)
		if got, h := l.deletes(l.look(), file); got != want {
			t.Errorf("an original that is %s: %s (%s); want %s", state, got, h.Why, want)
		}
	}
	storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_itemsources`)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, state, sourcepath)
		VALUES ('x', 'other', 'trailer', 'T', 'api', 'ready', $1)`, by)
	if got, h := l.deletes(l.look(), file); got != "held" {
		t.Errorf("an extra: %s (%s)", got, h.Why)
	}
	storetest.Exec(t, l.st, `UPDATE com_nalet_katalog_itemextras SET removedat = now()`)
	if got, h := l.deletes(l.look(), file); got != "goes" {
		t.Errorf("a removed extra: %s (%s)", got, h.Why)
	}
}

// A disk that is not there may have the file: of a library's folder and of the
// arrivals, each of which may be one inside a folder that is there, though the
// folder it is mounted on is gone too. The package store is none.
func TestWhichFoldersMayBeADisk(t *testing.T) {
	l := newLooking(t)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows')`)
	for name, c := range map[string]struct {
		at   string
		want string
	}{
		"a library's folder": {"m/disk/kids", "untold"},
		"the arrivals":       {"lib/.work/incoming", "untold"},
		"the package store":  {"packages", "goes"},
		"another folder":     {"m/disk/other", "goes"},
	} {
		t.Run(name, func(t *testing.T) {
			l.in(t)
			storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_playbackassets`)
			storetest.Exec(t, l.st, `DELETE FROM com_nalet_katalog_libraryfolders`)
			file := l.file("m/a/x.mkv")
			l.file("m/disk/beside.mkv")
			l.file("lib/.work/inbox/beside")
			l.has("a", l.dir+"/"+c.at+"/x.mkv")
			l.cfg.Share = l.dir
			storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f', 'kids', 'media', 'm/disk/kids')`)
			look := l.look()
			look = NewLook(l.cfg, append(look.mounts, &Mount{Path: l.cfg.PackagesRoot})) // as a removal has it
			if got, h := l.deletes(look, file); got != c.want {
				t.Errorf("%s (%s); want %s", got, h.Why, c.want)
			}
		})
	}
}

// A folder a removal left empty is no disk that is away: what is recorded in it
// and is not there is gone. Another folder without a file may be one.
func TestAFolderARemovalLeftEmptyIsNoDiskThatIsAway(t *testing.T) {
	l := newLooking(t)
	l.mkdir("films")
	l.has("a", l.dir+"/films/x.mkv")
	file := l.file("m/a/x.mkv")
	left, err := os.Stat(l.dir + "/films")
	if err != nil {
		t.Fatal(err)
	}
	for want, emptied := range map[string]os.FileInfo{"goes": left, "untold": nil} {
		look := NewLook(l.cfg, append(l.look().mounts, &Mount{Path: l.dir + "/films", Emptied: emptied}))
		if got, h := l.deletes(look, file); got != want {
			t.Errorf("%s (%s); want %s", got, h.Why, want)
		}
	}
}

// An original the packager moved into a version's folder the catalog does not
// know yet holds the file there, and no other: the folder it arrived in, which it
// left empty, is no disk that is away.
func TestAnOriginalThatWasMovedIsHeldWhereItIs(t *testing.T) {
	ctx := context.Background()
	l := newLooking(t)
	storetest.AddItem(t, l.st, rtOther, "movie", "Moved", "")
	pl, err := PlaceOf(ctx, l.st.Pool(), rtOther)
	if err != nil {
		t.Fatal(err)
	}
	l.mkdir("m/arrived")
	at := filepath.Join(PathsOf(l.cfg).ItemDir(pl), "versions", "77777777-0000-4000-8000-000000000077", "original.mkv")
	librarytest.Write(t, at, []byte("the film that was moved"))
	size, qh1, err := QH1(at)
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, qh1, state)
		VALUES ('s', $4, 'x', $1, $2, $3, 'present')`, l.dir+"/m/arrived/x.mkv", size, qh1, rtOther)
	if got, h := l.deletes(l.look(), at); got != "held" {
		t.Errorf("it: %s (%s)", got, h.Why)
	}
	if got, h := l.deletes(l.look(), l.file("m/a/x.mkv")); got != "goes" {
		t.Errorf("another file: %s (%s)", got, h.Why)
	}
}

// An attached subtitle's file that cannot be deleted is said to stay.
func TestAnAttachedSubtitlesFileThatCannotBeDeletedStays(t *testing.T) {
	l := newLooking(t)
	path := l.file("lib/movies/ot/other/subs/a.srt")
	shut(l, path, 0o555)
	if why := deleteAttached(context.Background(), l.st.Pool(), l.cfg, "other", path); !strings.Contains(why, "permission denied") || !exists(path) {
		t.Errorf("%q; it is there: %v", why, exists(path))
	}
}

// A retirement goes on with what it saw of the catalog's files for a minute.
func TestARetirementLooksAnewOnceItsLookIsOld(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	rt := f.recorded(t)
	look := func() *Look {
		l, err := f.r.lookFor(ctx, rt)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first := look()
	first.begun = time.Now()
	if look() != first {
		t.Error("a look just made is not used again")
	}
	first.begun = time.Now().Add(-2 * youngLook)
	if look() == first {
		t.Error("an old look is used again")
	}
}

// A file that is not where a link leads may be on a volume that is not mounted,
// whose folder's path is in the link's end alone.
func TestAVolumeThatIsNotMountedIsKnownByTheLinksEnd(t *testing.T) {
	l := newLooking(t)
	file := l.file("m/a/x.mkv")
	l.file("m/old/films/beside.mkv")
	l.has("a", l.link(l.dir+"/m/old/films/x.mkv", "m/by.mkv"))
	for _, away := range []bool{false, true} {
		look := l.look()
		if away {
			look.away = func(context.Context, Querier) (outOfReach, error) {
				return outOfReach{folders: []Folder{{AddedFolder: store.AddedFolder{Volume: "archive", Path: "films"}}}}, nil
			}
		}
		got, h := l.deletes(look, file)
		if want := map[bool]string{false: "goes", true: "untold"}[away]; got != want || away && !strings.Contains(h.Why, "is not mounted") {
			t.Errorf("not mounted: %v: %s (%s); want %s", away, got, h.Why, want)
		}
	}
}

// A hold that comes up once the event of a retirement is recorded leaves the
// original, and its title, as they were: the source is present again, the record
// does not say that the original was deleted, and once nothing holds it, it is
// retired.
func TestAnOriginalHeldOnceItsEventIsRecordedIsThereAgain(t *testing.T) {
	for name, c := range map[string]struct {
		holds func(t *testing.T, f *retireFixture) (free func())
		says  string
	}{
		"another title": {func(t *testing.T, f *retireFixture) func() {
			f.otherAt(t, f.original)
			return func() { storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'a-other'`) }
		}, "is a file of item " + rtOther},
		"what cannot be told": {func(t *testing.T, f *retireFixture) func() {
			circle := filepath.Join(f.p.Arrivals, "circle.mkv")
			if err := os.Symlink("circle.mkv", circle); err != nil {
				t.Fatal(err)
			}
			f.otherAt(t, circle)
			return func() { storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'a-other'`) }
		}, "cannot be told"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.recorded(t)
			if n := f.events(t); n != 1 {
				t.Fatalf("%d events are recorded", n)
			}
			free := c.holds(t, f)
			if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 {
				t.Errorf("the pass: %+v", rep)
			}
			s := f.source(t, rtSource)
			if s.State != SourcePresent || s.RetireEventID != nil || s.TrashPath != nil || !strings.Contains(deref(s.Error), c.says) {
				t.Errorf("its source is %s, event %s: %s", s.State, deref(s.RetireEventID), deref(s.Error))
			}
			if n := f.events(t); n != 0 || !exists(f.original) || !exists(f.en) {
				t.Errorf("%d events are recorded; the original is there: %v", n, exists(f.original))
			}
			free()
			// its failed step is tried again when someone asks for it
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = now() - interval '1 minute' WHERE step = 'retire'`)
			if rep := f.pass(t); rep.Originals != 1 || exists(f.original) || f.events(t) != 1 {
				t.Errorf("the pass once nothing holds it: %+v; %d events", rep, f.events(t))
			}
		})
	}
}

// A catalog that could not be asked fails no retirement: it goes on once it
// answers.
func TestARetirementTheCatalogDidNotAnswerGoesOn(t *testing.T) {
	for _, recorded := range []bool{false, true} {
		f := newRetireFixture(t)
		if recorded {
			f.recorded(t)
		}
		events := f.events(t)
		storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN sourcepath TO y`)
		_, _ = f.r.Pass(context.Background())
		if s := f.source(t, rtSource); s.State != SourceRetiring || !exists(f.original) || f.events(t) != events {
			t.Errorf("recorded: %v: its source is %s (%s); the original is there: %v; %d events", recorded, s.State, deref(s.Error),
				exists(f.original), f.events(t))
		}
		if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemprocessingsteps WHERE step = 'retire' AND status = 'failed'`); !recorded && n != 0 {
			t.Error("its retire step failed")
		}
		storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_itemextras RENAME COLUMN y TO sourcepath`)
		if rep := f.pass(t); rep.Originals != 1 || exists(f.original) {
			t.Errorf("recorded: %v: the next pass: %+v", recorded, rep)
		}
	}
}

// How long a look takes, and how long one action's files hold the locks, in a
// catalog of 100,000 titles with two originals each: KM_SPEED=1 measures it.
func TestHowLongALookTakes(t *testing.T) {
	if os.Getenv("KM_SPEED") == "" {
		t.Skip("KM_SPEED is not set")
	}
	ctx := context.Background()
	l := newLooking(t)
	const titles = 100000
	path := func(i, k int) string {
		return fmt.Sprintf("%s/m/%03d/Film %06d/Film %06d.%d.mkv", l.dir, i%1000, i, i, k)
	}
	for i := range titles {
		if err := os.MkdirAll(filepath.Dir(path(i, 0)), 0o755); err != nil {
			t.Fatal(err)
		}
		for k := range 2 {
			if err := os.WriteFile(path(i, k), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	storetest.Exec(t, l.st, `ALTER TABLE com_nalet_katalog_items DISABLE TRIGGER USER`)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_items (id, type, title) SELECT 'i' || g, 'movie', 'Film ' || g FROM generate_series(0, $1::int - 1) g`, titles)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
		SELECT 's' || g || '-' || k, 'i' || g, 'x', $2 || '/m/' || lpad((g % 1000)::text, 3, '0') || '/Film ' || lpad(g::text, 6, '0') ||
			'/Film ' || lpad(g::text, 6, '0') || '.' || k || '.mkv', 1, 'present'
		FROM generate_series(0, $1::int - 1) g, generate_series(0, 1) k`, titles, l.dir)
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		SELECT id, item_id, arrivalpath, true FROM com_nalet_katalog_itemsources WHERE id LIKE '%-0'`)
	storetest.Exec(t, l.st, `ANALYZE`)
	going := func(i int) Going {
		return Going{Path: path(i, 0), Real: path(i, 0), Own: func(h Holder) bool { return h.Item == fmt.Sprintf("i%d", i) }}
	}
	deletes := func(look *Look, i int) {
		g := going(i)
		if h, err := look.Delete(ctx, l.st.Pool(), g, func() error { return os.Remove(g.Real) }); err != nil || h.Why != "" {
			t.Fatal(h.Why, err)
		}
	}
	for i := range 5 {
		look, begin := l.look(), time.Now()
		if h := look.Ask(ctx, l.st.Pool(), going(i))[0]; h.Why != "" {
			t.Fatal(h.Why)
		}
		asked := time.Now()
		deletes(look, i)
		t.Logf("one file: the first look %s, then with the locks %s", asked.Sub(begin), time.Since(asked))
	}
	look, begin := l.look(), time.Now()
	var all []Going
	for i := 100; i < 200; i++ {
		all = append(all, going(i))
	}
	for _, h := range look.Ask(ctx, l.st.Pool(), all...) {
		if h.Why != "" {
			t.Fatal(h.Why)
		}
	}
	asked := time.Now()
	for i := 100; i < 200; i++ {
		deletes(look, i)
	}
	t.Logf("100 files of one action: the first look %s, then with the locks %s in all", asked.Sub(begin), time.Since(asked))
}
