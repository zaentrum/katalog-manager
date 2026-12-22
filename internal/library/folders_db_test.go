package library

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: the library folder an original was taken
// in from (migration 065).

type foldersFixture struct {
	st  *store.Store
	cfg config.Config
	p   Paths
}

// newFolders is a catalog in the time zone tz (the database's own for ""), its
// default folder the arrivals of the v2 layout, the media root before that.
func newFolders(t *testing.T, tz string) *foldersFixture {
	t.Helper()
	cfg := config.Config{Share: "/share", NFSRoot: "/share/media", PackagesRoot: "/share/packages",
		LibraryVolumes: map[string]string{"archive": "/archive"}}
	st := storetest.OpenInTimeZone(t, tz)
	storetest.AddItem(t, st, "film", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
	return &foldersFixture{st: st, cfg: cfg, p: PathsOf(cfg)}
}

// folder adds the folder id to the library, added when says, an SQL time.
func (f *foldersFixture) folder(t *testing.T, id, volume, path, when string) {
	t.Helper()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path, createdat)
		VALUES ($1, 'kids', $2, $3, `+when+`)`, id, volume, path)
}

// source adds an original of the film as its row says: its places ("": none),
// its state and when it was taken in, an SQL time.
func (f *foldersFixture) source(t *testing.T, id, arrival, libraryPath, state, when string) {
	t.Helper()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, librarypath, sizebytes, state,
			createdat, modifiedat) VALUES ($1, 'film', 'x.mkv', NULLIF($2, ''), NULLIF($3, ''), 1, $4, `+when+`, '2001-01-01')`,
		id, arrival, libraryPath, state)
}

// kept is the folder the original id keeps, "-" for none.
func (f *foldersFixture) kept(t *testing.T, id string) string {
	t.Helper()
	var folder string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(folder_id, '-') FROM com_nalet_katalog_itemsources WHERE id = $1`,
		id).Scan(&folder); err != nil {
		t.Fatal(err)
	}
	return folder
}

// The originals from before the catalog kept their folder get it where their
// row says it for certain, and stay not known, which is not the default folder,
// everywhere else: recorded without a place, in no library's folder, in the
// platform's own places, or gone before the folder at their place was added. No
// title is marked changed, and a second run finds nothing to do. So it is
// whatever the time zone of the database is.
func TestLC5TheOriginalsBeforeItGetTheFolderThatIsCertain(t *testing.T) {
	for _, tz := range []string{"UTC", "America/St_Johns", "Pacific/Auckland"} {
		t.Run(tz, func(t *testing.T) {
			f := newFolders(t, tz)
			f.folder(t, "f-in", "media", "/.work/incoming/kids", "now() - interval '1 hour'")
			f.folder(t, "f-out", "archive", "/films", "now() - interval '1 hour'")
			f.folder(t, "f-gone", "tapes", "/films", "now()")
			arrivals := f.p.Arrivals
			record := filepath.Join(f.p.Root, MoviesDir, "fi", "film", "versions", "v", "original.mkv")
			long, late := "now() - interval '2 hours'", "now()"
			for _, c := range []struct{ id, arrival, libraryPath, state, when, want string }{
				{"own", arrivals + "/A.mkv", "A.mkv", "present", long, "default"},
				{"added", arrivals + "/kids/A.mkv", "kids/A.mkv", "present", long, "f-in"},
				{"volume", "/archive/films/A.mkv", "", "present", long, "f-out"},
				{"root before", "/share/media/A.mkv", "", "present", long, "default"},
				{"root before, added", "/share/media/kids/A.mkv", "", "present", long, "f-in"},
				{"recorded, its place kept", record, "kids/A.mkv", "present", long, "f-in"},
				{"recorded", record + ".2", "", "present", long, "-"},
				{"no place", "", "", "deleted", long, "-"},
				{"beside", arrivals + "/kids2/A.mkv", "", "present", long, "default"},
				{"elsewhere", "/archive/other/A.mkv", "", "present", long, "-"},
				{"package", "/share/packages/movies/A.mkv", "", "present", long, "-"},
				{"gone, of the default folder", arrivals + "/B.mkv", "", "deleted", long, "default"},
				{"gone before the folder", arrivals + "/kids/B.mkv", "", "deleted", long, "-"},
				{"gone since the folder", arrivals + "/kids/C.mkv", "", "deleted", late, "f-in"},
			} {
				f.source(t, c.id, c.arrival, c.libraryPath, c.state, c.when)
				defer func() {
					if got := f.kept(t, c.id); got != c.want {
						t.Errorf("%s: %q, want %q", c.id, got, c.want)
					}
				}()
			}
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET modifiedat = '2001-01-01'`)
			ctx := context.Background()
			if n, err := f.p.KnownFolders(ctx, f.st.Pool()); err != nil || n != 9 {
				t.Errorf("KnownFolders: %d, %v, want 9", n, err)
			}
			if n, err := f.p.KnownFolders(ctx, f.st.Pool()); err != nil || n != 0 {
				t.Errorf("KnownFolders again: %d, %v, want 0", n, err)
			}
			if n := storetest.Count(t, f.st, `SELECT (SELECT count(*) FROM com_nalet_katalog_itemsources WHERE modifiedat <> '2001-01-01')
				+ (SELECT count(*) FROM com_nalet_katalog_items WHERE modifiedat <> '2001-01-01')`); n != 0 {
				t.Errorf("%d rows are marked changed", n)
			}
		})
	}
}

// It goes through more rows than it reads at once, those it can tell nothing
// of among them, and keeps what a row has.
func TestLC5ManyOriginalsGetTheirFolder(t *testing.T) {
	f := newFolders(t, "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, folder_id)
		SELECT 's-' || lpad(n::text, 5, '0'), 'film', 'x.mkv', CASE WHEN n % 3 = 0 THEN '/elsewhere/' ELSE $1 || '/' END || n || '.mkv',
			1, 'present', CASE WHEN n % 100 = 1 THEN 'f-taken-out' END
		FROM generate_series(1, $2::int) n`, f.p.Arrivals, 2*knownFoldersBatch+500)
	if _, err := f.p.KnownFolders(context.Background(), f.st.Pool()); err != nil {
		t.Fatal(err)
	}
	for folder, want := range map[string]int{"default": 1650, "f-taken-out": 25, "-": 825} {
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE COALESCE(folder_id, '-') = $1`,
			folder); n != want {
			t.Errorf("%d originals of %q, want %d", n, folder, want)
		}
	}
}

// The migration goes onto a catalog that has originals and one that has none,
// writes no row, and once more changes nothing: every original is of a folder
// that is not known until the service told it. An original taken in by the
// release before, which knows no such column, is not known either, and gets its
// folder at the next start.
func TestLC5TheMigrationWritesNoRow(t *testing.T) {
	f := newFolders(t, "")
	ctx := context.Background()
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_itemsources DROP COLUMN folder_id`)
	f.source(t, "before", f.p.Arrivals+"/A.mkv", "A.mkv", "present", "now()")
	if ready, err := store.SourceFoldersReady(ctx, f.st.Pool()); err != nil || ready {
		t.Fatalf("ready without the column: %v, %v", ready, err)
	}
	if n, err := f.p.KnownFolders(ctx, f.st.Pool()); err != nil || n != 0 {
		t.Errorf("KnownFolders without the migration: %d, %v", n, err)
	}
	var row, after string
	read := func(into *string) {
		t.Helper()
		if err := f.st.Pool().QueryRow(ctx, `SELECT ctid::text || ' ' || xmin::text FROM com_nalet_katalog_itemsources`).Scan(into); err != nil {
			t.Fatal(err)
		}
	}
	read(&row)
	for range 2 {
		if err := f.st.EnsureSourceFolders(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if read(&after); row != after || f.kept(t, "before") != "-" {
		t.Errorf("the row was %s and is %s, its folder %q", row, after, f.kept(t, "before"))
	}
	f.source(t, "older release", f.p.Arrivals+"/B.mkv", "B.mkv", "present", "now()")
	if n, err := f.p.KnownFolders(ctx, f.st.Pool()); err != nil || n != 2 || f.kept(t, "older release") != "default" {
		t.Errorf("KnownFolders: %d, %v", n, err)
	}
	storetest.Exec(t, f.st, `DROP TABLE com_nalet_katalog_itemsources CASCADE`)
	if err := f.st.EnsureSourceFolders(ctx); err != nil {
		t.Errorf("on a catalog without originals: %v", err)
	}
}

// The names of the library's files are given with the original's folder kept:
// the place it had among the arrivals goes from its row.
func TestLC5TheNeutralNamesKeepTheFolder(t *testing.T) {
	f := newNamesFixture(t)
	if _, err := f.names(t); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE id = $1 AND librarypath IS NULL
		AND folder_id = 'default'`, nnSource); n != 1 {
		t.Error("the original does not keep the default folder")
	}
}

// The adoption keeps with each original the folder it lay in before: the plan
// says it, whether the original goes to the arrivals or into its version. A
// revert takes its own rows out again.
func TestLC5TheAdoptionKeepsTheFolder(t *testing.T) {
	f := newVersionsFixture(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ('f-taken', 'kids', 'media', '/media/Taken (2022)')`)
	if rep, err := f.migration(t).Adopt(context.Background(), nil); err != nil || rep.Failed+rep.Refused+rep.Stale+rep.Busy != 0 {
		t.Fatalf("Adopt: %+v, %v", rep, err)
	}
	for item, want := range map[string]string{mgFilm: "default", mgInto: "default", mgTaken: "f-taken"} {
		if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE item_id = $1 AND folder_id = $2`,
			item, want); n != 1 {
			t.Errorf("the original of %s does not keep the folder %s", item, want)
		}
	}
}
