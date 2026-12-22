package itemactions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C5 of the specification: a title's file lies in any library's
// folder, on whichever volume.

// folderOn adds the folder path of the volume to the library Kids, of the id
// f-<volume>.
func folderOn(t *testing.T, st *store.Store, volume, path string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows') ON CONFLICT DO NOTHING`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ('f-' || $1::varchar, 'kids', $1::varchar, $2)`, volume, path)
}

// archived is newRemoving with the further volume archive, its folder shows a
// library's, and the two episodes that have a file moved there.
func archived(t *testing.T) (r *removing, volume string) {
	t.Helper()
	r, volume = newRemoving(t, "legacy"), t.TempDir()
	r.svc.cfg.LibraryVolumes = map[string]string{"archive": volume}
	folderOn(t, r.st, "archive", "/shows")
	librarytest.Write(t, filepath.Join(r.cfg.NFSRoot, "other.mkv"), []byte("another file"))
	r.place(t, rmDirect, filepath.Join(volume, "shows", "A Series", "1.mkv"))
	r.place(t, rmSeasonal, filepath.Join(volume, "shows", "A Series", "2.mkv"))
	return r, volume
}

// A removal with the files deletes one in a folder of a library as one under the
// media root, and the folders it leaves empty up to the library's folder, which
// stays.
func TestLC5ARemovalDeletesFilesInALibrarysFolder(t *testing.T) {
	r, volume := archived(t)
	res, err := r.svc.RemoveItem(context.Background(), series, true, false, "")
	if err != nil || res.FilesRemoved != 2 || len(res.Errors) != 0 {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	if there(r.original[rmDirect]) || there(filepath.Join(volume, "shows", "A Series")) || !there(filepath.Join(volume, "shows")) {
		t.Error("the files, or the folder they left empty, are there still, or the library's folder is not")
	}
}

// A folder of a library that is not there, or is empty, as that of a disk that
// is not mounted, while the catalog has files in it, refuses the removal.
func TestLC5AFolderOutOfReachRefusesTheRemoval(t *testing.T) {
	for name, back := range map[string]bool{"gone": false, "empty": true} {
		t.Run(name, func(t *testing.T) {
			r, volume := archived(t)
			shows := filepath.Join(volume, "shows")
			if err := os.Rename(shows, filepath.Join(volume, "away")); err != nil {
				t.Fatal(err)
			}
			if back {
				mkdir(t, shows)
			}
			_, err := r.svc.RemoveItem(context.Background(), series, true, false, "")
			refusal(t, err, "FOLDER_NOT_THERE", shows)
			if !r.has(t, rmDirect) || !r.has(t, series) {
				t.Error("the refused removal took a title")
			}
		})
	}
}

// A volume that is not mounted has no folder here to look in. A title whose file
// may lie in a library's folder on it is not removed with its files, and
// nothing of it goes, also not by an extra's file; without the files it goes. A
// file that lies elsewhere stays and is noted, as ever.
func TestLC5AVolumeThatIsNotMountedRefusesTheRemoval(t *testing.T) {
	r, volume := archived(t)
	r.svc.cfg.LibraryVolumes = nil
	if p, err := r.svc.PreviewRemoval(context.Background(), series); err != nil || p.Refused == nil || !strings.Contains(*p.Refused, "archive:/shows") {
		t.Errorf("the preview: %+v, %v", p, err)
	}
	_, err := r.svc.RemoveItem(context.Background(), series, true, false, "")
	refusal(t, err, "FOLDER_NOT_THERE", "nothing was removed", "archive:/shows")
	if !r.has(t, rmDirect) || !r.has(t, series) || !there(r.original[rmDirect]) {
		t.Error("the refused removal took a title or its file")
	}
	r.place(t, rmDirect, filepath.Join(volume, "other", "1.mkv"))
	if res, err := r.svc.RemoveItem(context.Background(), rmDirect, true, false, ""); err != nil || !res.Deleted || !there(r.original[rmDirect]) ||
		!strings.Contains(strings.Join(res.Errors, "\n"), "lies in no library's folder: it stays") {
		t.Errorf("a title whose file lies elsewhere: %+v, %v", res, err)
	}
	extra := filepath.Join(volume, "shows", "A Series", "extras", "One.mkv")
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath)
		VALUES ('x-far', $1, 'trailer', 'One', 'api', $2)`, series, extra)
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_playbackassets SET path = '/elsewhere/' || id WHERE item_id = $1`, rmSeasonal)
	_, err = r.svc.RemoveItem(context.Background(), series, true, false, "")
	refusal(t, err, "FOLDER_NOT_THERE", "archive:/shows")
	if res, err := r.svc.RemoveItem(context.Background(), series, false, false, ""); err != nil || !res.Deleted {
		t.Errorf("without the files: %+v, %v", res, err)
	}
}

// The titles of a folder taken out of its library stay the catalog's, and their
// files are nobody's to delete: a removal keeps them, and says so.
func TestLC5AFileInNoLibrarysFolderStays(t *testing.T) {
	r, _ := archived(t)
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE id = 'f-archive'`)
	res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
	if err != nil || !res.Deleted || res.FilesRemoved != 0 {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	said := strings.Join(res.Errors, "\n")
	for _, id := range []string{rmDirect, rmSeasonal} {
		if !there(r.original[id]) || !strings.Contains(said, "media: "+r.original[id]+" lies in no library's folder: it stays") {
			t.Errorf("the file of %s is there %v; the removal says:\n%s", id, there(r.original[id]), said)
		}
	}
}

// replacingInFolders is newReplacing with a library's folder on a further volume.
func replacingInFolders(t *testing.T) (*replacing, string) {
	t.Helper()
	f := newReplacing(t)
	volume, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.cfg.LibraryVolumes = map[string]string{"archive": volume}
	f.svc = New(f.st, f.cfg, processing.New(f.st.Pool()), nil).WithReencoder(f.re)
	folderOn(t, f.st, "archive", "/films")
	return f, volume
}

// A title is given a file in a folder of a library, and its old one there goes
// when asked, with the folder it leaves empty; not asked, it is said to be a
// title of its own at the next scan, as under the media root.
func TestLC5AFileInALibrarysFolderIsATitlesFile(t *testing.T) {
	f, volume := replacingInFolders(t)
	first, second := filepath.Join(volume, "films", "a", "1.mkv"), filepath.Join(volume, "films", "b", "2.mkv")
	librarytest.Write(t, first, []byte("first"))
	librarytest.Write(t, second, []byte("second"))
	if res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: first}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: second, DeleteOldFile: true})
	if err != nil || !res.OldFileDeleted || there(filepath.Dir(first)) || !there(filepath.Join(volume, "films")) {
		t.Fatalf("the old file in a library's folder: %+v, %v", res, err)
	}
	res, err = f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur})
	if err != nil || !there(second) || !strings.Contains(res.Message, "the old file stays, in a library's folder: the next scan takes it in") {
		t.Errorf("the old file not asked to go: %+v, %v", res, err)
	}
}

// A folder given to a library by the operation, or taken out of one since, is a
// place a title's file is recorded in: while its volume is away, or no longer
// told to the service, an old file that a title there may lead to stays.
func TestLC5AnOldFileStaysWhileAFolderAddedOrTakenOutIsAway(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		takenOut, untold bool // the folder is taken out; the service is told of no volume
		says             string
	}{
		"added":                        {says: "/archive/films is missing or empty"},
		"added, its volume untold":     {untold: true, says: "the volume of the library's folder archive:/films is not mounted"},
		"taken out":                    {takenOut: true, says: "it lies in no folder the catalog looks in"},
		"taken out, its volume untold": {takenOut: true, untold: true, says: "it lies in no folder the catalog looks in"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplacing(t)
			f.cfg.Share = f.dir
			f.cfg.LibraryVolumes = map[string]string{"archive": filepath.Join(f.dir, "volumes", "archive")}
			mkdir(t, filepath.Join(f.dir, "volumes", "other")) // the folder of the volumes is not empty without it
			films := filepath.Join(f.dir, "volumes", "archive", "films")
			link(t, f.old, filepath.Join(films, "Other.mkv"))
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'movies')`)
			l, _, err := f.st.AddLibraryFolder(ctx, "kids", store.NewFolder{Place: library.NewFolderRules(f.cfg).Place("archive", "/films")}, "a")
			if err != nil {
				t.Fatal(err)
			}
			f.alsoAt(t, filepath.Join(films, "Other.mkv"))
			if c.takenOut {
				if _, _, err := f.st.RemoveLibraryFolder(ctx, "kids", l.Folders[0].ID, "a"); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Rename(filepath.Join(f.dir, "volumes", "archive"), filepath.Join(f.dir, "away")); err != nil {
				t.Fatal(err)
			}
			if c.untold {
				f.cfg.LibraryVolumes = nil
			}
			// The volumes lie beside the media volume, as in a deployment.
			f.cfg.Share = filepath.Join(f.dir, "media")
			f.svc = New(f.st, f.cfg, processing.New(f.st.Pool()), nil).WithReencoder(f.re)
			if res := f.drop(t); res.OldFileDeleted || !there(f.old) || !strings.Contains(res.Message, c.says) {
				t.Errorf("%+v; the old file is there: %v; want it kept, saying %q", res, there(f.old), c.says)
			}
		})
	}
}

// takingOut takes the folder f-archive out of its library, as
// removeLibraryFolder does, and does not end: the caller ends it.
func takingOut(t *testing.T, st *store.Store) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.ConnectConfig(ctx, st.Pool().Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{`SELECT pg_advisory_xact_lock(hashtext('katalog-libraries/' || current_schema()))`,
		`DELETE FROM com_nalet_katalog_libraryfolders WHERE id = 'f-archive'`} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	return tx
}

// deletingInAFolder are the deletions that reach into a library's folder: a
// replace's old file and a removal's. Each answers the file, what deletes it,
// which says what it answers of the file, and the service.
func deletingInAFolder() map[string]func(t *testing.T) (file string, run func() (string, error), svc *Service) {
	ctx := context.Background()
	return map[string]func(t *testing.T) (string, func() (string, error), *Service){
		"a replace": func(t *testing.T) (string, func() (string, error), *Service) {
			f, volume := replacingInFolders(t)
			file := filepath.Join(volume, "films", "a", "1.mkv")
			librarytest.Write(t, file, []byte("first"))
			if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: file}); err != nil {
				t.Fatal(err)
			}
			return file, func() (string, error) {
				res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, DeleteOldFile: true})
				return res.Message, err
			}, f.svc
		},
		"a removal": func(t *testing.T) (string, func() (string, error), *Service) {
			r, _ := archived(t)
			return r.original[rmDirect], func() (string, error) {
				res, err := r.svc.RemoveItem(ctx, rmDirect, true, false, "")
				return strings.Join(res.Errors, "\n"), err
			}, r.svc
		},
	}
}

// A file whose folder is taken out of its library while a deletion waits for it
// is nobody's to delete any more, and stays; one whose folder stays in goes. A
// taking out that does not end keeps the file too.
func TestLC5AFileWhoseFolderIsTakenOutMeanwhileStays(t *testing.T) {
	ctx := context.Background()
	type answer struct {
		said string
		err  error
	}
	for name, of := range deletingInAFolder() {
		for _, out := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, taken out: %v", name, out), func(t *testing.T) {
				file, run, svc := of(t)
				tx := takingOut(t, svc.st)
				done := make(chan answer, 1)
				go func() {
					said, err := run()
					done <- answer{said, err}
				}()
				on, err := pgx.ConnectConfig(ctx, svc.st.Pool().Config().ConnConfig)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = on.Close(ctx) }()
				waits(t, on, "advisory", 1)
				end := tx.Rollback
				if out {
					end = tx.Commit
				}
				if err := end(ctx); err != nil {
					t.Fatal(err)
				}
				a := <-done
				if a.err != nil || there(file) != out || strings.Contains(a.said, "its folder was taken out of its library meanwhile") != out {
					t.Errorf("%q, %v; the file is there: %v", a.said, a.err, there(file))
				}
			})
		}
		t.Run(name+", a taking out that does not end", func(t *testing.T) {
			file, run, svc := of(t)
			svc.fileWait = 50 * time.Millisecond
			takingOut(t, svc.st)
			said, err := run()
			if err != nil {
				said = err.Error()
			}
			if !there(file) || !strings.Contains(said, "could not be") {
				t.Errorf("%q; the file is there: %v", said, there(file))
			}
		})
	}
}

// A folder is not taken out of its library while a file goes from it: who takes
// it out waits for the deletion, which waits for a writer, and all three are
// done.
func TestLC5AFolderIsTakenOutAfterTheFileWent(t *testing.T) {
	ctx := context.Background()
	for name, of := range deletingInAFolder() {
		t.Run(name, func(t *testing.T) {
			file, run, svc := of(t)
			on, err := pgx.ConnectConfig(ctx, svc.st.Pool().Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = on.Close(ctx) }()
			writer, err := svc.st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(ctx) }()
			if _, err := writer.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET path = path WHERE id = 'none'`); err != nil {
				t.Fatal(err)
			}
			deleted, out := make(chan error, 1), make(chan error, 1)
			go func() { _, err := run(); deleted <- err }()
			waits(t, on, "relation", 1)
			go func() { _, _, err := svc.st.RemoveLibraryFolder(ctx, "kids", "f-archive", "a"); out <- err }()
			waits(t, on, "advisory", 1)
			if err := writer.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-deleted; err != nil || there(file) {
				t.Errorf("the deletion: %v; the file is there: %v", err, there(file))
			}
			if err := <-out; err != nil {
				t.Errorf("the folder taken out: %v", err)
			}
		})
	}
}

// A library's folder named as a folder of extras holds titles' files.
func TestLC5AFileInALibrarysFolderNamedAsExtras(t *testing.T) {
	f, volume := replacingInFolders(t)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_libraryfolders SET path = '/Trailers' WHERE id = 'f-archive'`)
	path := filepath.Join(volume, "Trailers", "1.mkv")
	librarytest.Write(t, path, []byte("a film"))
	if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: path}); err != nil {
		t.Error(err)
	}
}

// A file in no folder of a library is no title's file, and an old one there
// stays, whatever is asked.
func TestLC5AReplaceIsHeldToTheLibrariesFolders(t *testing.T) {
	f, volume := replacingInFolders(t)
	inside, outside := filepath.Join(volume, "films", "1.mkv"), filepath.Join(volume, "other", "1.mkv")
	librarytest.Write(t, inside, []byte("inside"))
	librarytest.Write(t, outside, []byte("outside"))
	link(t, filepath.Dir(outside), filepath.Join(volume, "films", "out"))
	for path, says := range map[string]string{
		outside: "is not under the media root or a library's folder",
		filepath.Join(volume, "films", "..", "other", "1.mkv"): "is not under the media root or a library's folder",
		filepath.Join(volume, "films", "out", "1.mkv"):         "leads out of",
	} {
		_, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: path})
		if r := sourceRefusal(t, err); r.Code != "SOURCE_REFUSED" || !strings.Contains(r.Message, says) {
			t.Errorf("%s: %s %q, want one saying %q", path, r.Code, r.Message, says)
		}
	}
	if _, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: inside}); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_libraryfolders WHERE id = 'f-archive'`)
	res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur, DeleteOldFile: true})
	if err != nil || res.OldFileDeleted || !there(inside) {
		t.Errorf("an old file in no library's folder: %+v, %v", res, err)
	}
}

// With the v2 layout both originals keep the folder they arrived in: the new
// one its own, also handed over beside the arrivals, and the old one, from
// before the catalog kept folders, gets its own when it gets its source.
func TestLC5AReplaceKeepsTheFoldersWithTheV2Layout(t *testing.T) {
	l := newV2Library(t)
	l.svc.cfg.Share = filepath.Dir(l.cfg.NFSRoot)
	rel, err := filepath.Rel(l.svc.cfg.Share, l.p.Arrivals)
	if err != nil {
		t.Fatal(err)
	}
	folderOn(t, l.st, "media", "/"+rel+"/films")
	old := filepath.Join(l.p.Arrivals, "films", "Old.mkv")
	librarytest.Write(t, old, []byte("the old original"))
	storetest.AddItem(t, l.st, v2Film, "movie", "A Film", "")
	file(t, l.st, v2Film, old)
	handed := filepath.Join(l.p.ReplaceDir(), "New.mkv")
	librarytest.Write(t, handed, []byte("the new original"))
	if res, err := l.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: v2Film, Path: handed}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	for path, want := range map[string]string{old: "f-media", filepath.Join(l.p.Arrivals, "New.mkv"): "default"} {
		if n := storetest.Count(t, l.st, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1 AND folder_id = $2`,
			path, want); n != 1 {
			t.Errorf("the original %s does not keep the folder %s", path, want)
		}
	}
}
