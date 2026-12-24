package library

import (
	"context"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// asked is a catalog with the film "x", which plays a file of its own, and a
// file somebody handed over as it.
type asked struct {
	*looking
	path, own string
}

func newAsked(t *testing.T) *asked {
	t.Helper()
	l := newLooking(t)
	a := &asked{l, l.file("m/a/handed over.mkv"), l.file("m/x/X.mkv")}
	l.file("m/x/beside.mkv") // without the film's its folder is no disk's that is away
	storetest.AddItem(t, l.st, "x", "movie", "X", "")
	storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes) VALUES ('x', 'x', $1, 4)`, a.own)
	return a
}

// says checks why the film may not be named for the file at path: want is part
// of it, "" that it may.
func (a *asked) says(path, want string) {
	a.t.Helper()
	why, err := Unplayed(context.Background(), a.st.Pool(), a.cfg, path, "x")
	if err != nil || (why == "") != (want == "") || !strings.Contains(why, want) {
		a.t.Errorf("%q, %v; want %q", why, err, want)
	}
}

// A title's file is looked at whatever size it was kept with, unless that is
// another file's: none, 0 as an ingest that said none left it, or the size of the
// link it is played by.
func TestAFileOfAnUnknownSizeMayBeTheOneHandedOver(t *testing.T) {
	const asset = `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes) VALUES ('o', 'other', $1, NULLIF($2::bigint, -1))`
	const source = `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state) VALUES ('o', 'other', 'o', $1, $2, 'present')`
	const extra = `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, sourcepath, sourcesize, registeredby)
		VALUES ('o', 'other', 'trailer', 'Trailer', $1, NULLIF($2::bigint, -1), 'api')`
	const very = "a title of the library has this very file"
	for name, c := range map[string]struct {
		sql  string
		size int64 // -1 for none
		want string
	}{
		"a title's, none":            {asset, -1, very},
		"a title's, 0":               {asset, 0, very},
		"a title's, a link's":        {asset, 90, very},
		"a title's, another file's":  {asset, 5000, ""},
		"an original's, 0":           {source, 0, very},
		"an original's, a link's":    {source, 90, very},
		"an extra's, none":           {extra, -1, very},
		"an extra's, 0":              {extra, 0, very},
		"an extra's, another file's": {extra, 5000, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAsked(t)
			by := a.dir + "/m/b/by.mkv"
			a.mkdir("m/b")
			if err := os.Link(a.path, by); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, a.st, c.sql, by, c.size)
			a.says(a.path, c.want)
		})
	}
}

// What is handed over is a file of its own: not a folder, nor a part of a
// package, by whatever path.
func TestWhatIsNoFileOfItsOwnIsNamedNothingFor(t *testing.T) {
	a := newAsked(t)
	part := a.file("packages/other/video.mp4")
	a.says(a.path, "")
	a.says(a.dir+"/m/a", "it is no file")
	a.says(part, "where the packages are")
	a.says(a.link(part, "m/a/linked.mp4"), "where the packages are")
	a.says(a.link(a.dir+"/packages/other", "m/a/folder")+"/video.mp4", "where the packages are")
	a.says(a.dir+"/m/a/none.mkv", "cannot be read")
}

// A title's file that is not there is another only when its disk is there: a
// folder that is empty or missing, a volume that is not mounted, a link into
// nothing, or a path nobody can follow leave it open.
func TestAFileWhoseDiskIsAwayMayBeTheOneHandedOver(t *testing.T) {
	const told = "cannot be told"
	for name, c := range map[string]struct {
		path func(a *asked) string
		want string
	}{
		"gone, its folder there":      {func(a *asked) string { return a.dir + "/m/x/gone.mkv" }, ""},
		"gone with its folder":        {func(a *asked) string { return a.dir + "/m/none/gone.mkv" }, ""},
		"its folder is empty":         {func(a *asked) string { a.mkdir("m/disk"); return a.dir + "/m/disk/o.mkv" }, "is empty"},
		"the root is missing":         {func(a *asked) string { return a.dir + "/lib/movies/o.mkv" }, "missing or empty"},
		"in no folder of the catalog": {func(a *asked) string { return "/no-such-folder/o.mkv" }, "no folder the catalog looks in"},
		"the volume is not mounted": {func(a *asked) string {
			storetest.Exec(a.t, a.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
			storetest.Exec(a.t, a.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path) VALUES ('f', 'kids', 'archive', '/disk/kids')`)
			return a.dir + "/m/disk/kids/o.mkv"
		}, "is not mounted"},
		"a link into nothing":   {func(a *asked) string { return a.link(a.dir+"/m/none/o.mkv", "m/x/link.mkv") }, told},
		"links in a circle":     {func(a *asked) string { return a.link("circle.mkv", "m/x/circle.mkv") }, told},
		"a title's other file":  {func(a *asked) string { return a.file("m/b/o.mkv") }, ""},
		"a folder with a title": {func(a *asked) string { a.mkdir("m/b"); return a.dir + "/m/b" }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAsked(t)
			a.has("o", c.path(a))
			a.says(a.path, c.want)
		})
	}
}

// A disk that answers with an error, or not at all, leaves open whose file is on
// it, and holds a refusal up no longer than a moment.
func TestADiskThatDoesNotAnswerLeavesItOpen(t *testing.T) {
	a := newAsked(t)
	by := a.file("m/b/o.mkv")
	a.has("o", by)
	defer func() { playedStat = os.Stat }()
	for _, err := range []error{syscall.ESTALE, syscall.ENOTCONN, syscall.EIO, syscall.EACCES} {
		playedStat = func(path string) (os.FileInfo, error) {
			if path == by {
				return nil, &os.PathError{Op: "stat", Path: path, Err: err}
			}
			return os.Stat(path)
		}
		a.says(a.path, "whether it is "+by+" cannot be told")
	}
	never := make(chan struct{})
	defer close(never)
	playedStat = func(path string) (os.FileInfo, error) {
		if path == by {
			<-never
		}
		return os.Stat(path)
	}
	began := time.Now()
	a.says(a.path, noAnswer)
	if took := time.Since(began); took > 3*playedAnswer {
		t.Errorf("it took %s", took)
	}
	playedStat = os.Stat
	a.says(a.path, "")
}

// A file that comes back while it is looked for is looked at.
func TestAFileThatComesBackIsLookedAt(t *testing.T) {
	a := newAsked(t)
	by := a.dir + "/m/a/by.mkv"
	if err := os.Link(a.path, by); err != nil {
		t.Fatal(err)
	}
	a.has("o", by)
	defer func() { playedStat = os.Stat }()
	first := true
	playedStat = func(path string) (os.FileInfo, error) {
		if path == by && first {
			first = false
			return nil, os.ErrNotExist
		}
		return os.Stat(path)
	}
	a.says(a.path, "a title of the library has this very file")
}

// Of more files than are looked at nothing is told.
func TestOfTooManyFilesNothingIsTold(t *testing.T) {
	a := newAsked(t)
	add := func(n int) {
		storetest.Exec(t, a.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path)
			SELECT gen_random_uuid()::varchar, 'other', $1 || gen_random_uuid() FROM generate_series(1, $2::int)`, a.dir+"/m/a/", n)
	}
	add(playedAtMost - 1) // with the film's own they are as many as are looked at
	a.says(a.path, "")
	add(1)
	a.says(a.path, "too many files")
}

// The film is named only while it has a file that can be read, or the episode
// whose file covers it does: the file handed over may be the only one otherwise.
func TestATitleWithoutAFileIsNotNamed(t *testing.T) {
	const covered = `UPDATE com_nalet_katalog_playbackassets SET item_id = 'other' WHERE id = 'x'`
	for name, c := range map[string]struct {
		do   func(a *asked)
		want string
	}{
		"its file is there": {func(a *asked) {}, ""},
		"it is gone":        {func(a *asked) { remove(a.t, a.own) }, "no file of item x can be read"},
		"it is empty":       {func(a *asked) { write(a.t, a.own, "") }, "no file of item x can be read"},
		"it has none": {func(a *asked) {
			storetest.Exec(a.t, a.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'x'`)
		}, "no file of item x can be read"},
		"its trailer alone is there": {func(a *asked) {
			remove(a.t, a.own)
			storetest.Exec(a.t, a.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, kind) VALUES ('t', 'x', $1, 'trailer')`, a.file("m/x/trailer.mkv"))
		}, "no file of item x can be read"},
		"its package is there": {func(a *asked) {
			remove(a.t, a.own)
			storetest.Exec(a.t, a.st, `UPDATE com_nalet_katalog_playbackassets SET kind = 'packaged', path = $1 WHERE id = 'x'`, a.file("packages/x/manifest.json"))
		}, ""},
		"it is covered by an episode": {func(a *asked) {
			storetest.Exec(a.t, a.st, covered)
			storetest.Exec(a.t, a.st, `UPDATE com_nalet_katalog_items SET coveredby = 'other' WHERE id = 'x'`)
		}, ""},
		"the episode that covers it has none": {func(a *asked) {
			remove(a.t, a.own)
			storetest.Exec(a.t, a.st, covered)
			storetest.Exec(a.t, a.st, `UPDATE com_nalet_katalog_items SET coveredby = 'other' WHERE id = 'x'`)
		}, "no file of item x can be read"},
		"the file is the episode's that covers it, of another size": {func(a *asked) {
			storetest.Exec(a.t, a.st, covered)
			storetest.Exec(a.t, a.st, `UPDATE com_nalet_katalog_items SET coveredby = 'other' WHERE id = 'x'`)
			by := a.dir + "/m/x/by.mkv"
			if err := os.Link(a.path, by); err != nil {
				a.t.Fatal(err)
			}
			storetest.Exec(a.t, a.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1, sizebytes = 5000 WHERE id = 'x'`, by)
		}, "a title of the library has this very file"},
		"it was removed": {func(a *asked) {
			storetest.Exec(a.t, a.st, `DELETE FROM com_nalet_katalog_items WHERE id = 'x'`)
		}, "was removed meanwhile"},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAsked(t)
			c.do(a)
			a.says(a.path, c.want)
		})
	}
}

func remove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
		t.Fatal(err)
	}
}
