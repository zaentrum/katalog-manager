package store_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C3 of the specification: who writes a series' seasons and episodes
// at once waits for the other, and neither is given up as a deadlock.

// Two writers make the episodes of one series at the same moment, right under
// it and under its season: every episode is made.
func TestLC3EpisodesOfOneSeriesMadeAtOnce(t *testing.T) {
	for _, parents := range [][2]string{{"s1", "s1"}, {"s1s1", "s1s1"}, {"s1", "s1s1"}} {
		st := showsAndFilms(t)
		ctx, stop := context.WithTimeout(context.Background(), 30*time.Second)
		const each = 100
		done := make(chan error, 2)
		for w, parent := range parents {
			go func() {
				for i := range each {
					if _, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, seasonnumber, episodenumber)
						VALUES ($1, 'episode', 'New', $2, 1, $3)`, fmt.Sprintf("new%d-%d", w, i), parent, i); err != nil {
						done <- fmt.Errorf("episode %d of writer %d: %w", i, w, err)
						return
					}
				}
				done <- nil
			}()
		}
		for range parents {
			if err := <-done; err != nil {
				t.Errorf("under %v: %v", parents, err)
			}
		}
		stop()
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id LIKE 'new%' AND library_id = 'shows'`); n != 2*each {
			t.Errorf("under %v: %d episodes made, want %d", parents, n, 2*each)
		}
	}
}

// An episode made under a season while its series moves waits for the move,
// and goes along.
func TestLC3AnEpisodeUnderASeasonWhileItsSeriesMoves(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	mover, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mover.Rollback(ctx) }()
	// What MoveTitles does first.
	if _, err := mover.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = 's1' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id)
			VALUES ('new', 'episode', 'New', 's1s1')`)
		done <- err
	}()
	waits(t, "the episode", done)
	if _, err := mover.Exec(ctx, `UPDATE com_nalet_katalog_items SET library_id = 'kids' WHERE id = 's1'`); err != nil {
		t.Fatalf("the move: %v", err)
	}
	if err := mover.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ends(t, "the episode", done)
	if got := libraryOf(t, st, "new"); got != "kids" {
		t.Errorf("the episode is in %q, its series in kids", got)
	}
}

// A delete that moves the titles takes a series before its seasons, whatever
// their ids, as a writer of an episode does.
func TestLC3ADeleteTakesASeriesBeforeItsSeasons(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "z", "series", "Another Show", "")
	storetest.AddItem(t, st, "a", "season", "Season 1", "z")
	writer, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	// A writer halfway: it has the series, and not yet the season.
	if _, err := writer.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = 'z' FOR NO KEY UPDATE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := st.DeleteLibrary(ctx, "shows", str("kids"), "an admin")
		done <- err
	}()
	waits(t, "the delete", done)
	if _, err := writer.Exec(ctx, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id)
		VALUES ('new', 'episode', 'New', 'a')`); err != nil {
		t.Fatalf("the episode: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	ends(t, "the delete", done)
	if got := libraryOf(t, st, "new"); got != "kids" {
		t.Errorf("the episode is in %q, want kids", got)
	}
}

// What a scan says of the default folder waits for no change of a library:
// only giving the folder to a library does.
func TestLC3AWordOnTheDefaultFolderWaitsForNoOne(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('katalog-libraries/' || current_schema()))`); err != nil {
		t.Fatal(err)
	}
	short, stop := context.WithTimeout(ctx, 3*time.Second)
	defer stop()
	if _, err := st.Pool().Exec(short, `UPDATE com_nalet_katalog_libraryfolders SET reachable = true WHERE isdefault`); err != nil {
		t.Errorf("the folder's state is not written while a library changes: %v", err)
	}
}

// A first library deleted with the library its titles move to gives that one
// the default folder, which keeps its own scan mode: the catalog makes no
// other first library.
func TestLC3AFirstLibraryHandsItsDefaultFolderOn(t *testing.T) {
	st := showsAndFilms(t)
	ctx := context.Background()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET scanmode = 'schedule', scaninterval = 7 WHERE id = 'kids'`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET scanmode = 'manual' WHERE id = 'shows'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, volume, path)
		VALUES ('added', 'shows', 'media', '/media/more')`)
	if _, err := st.DeleteLibrary(ctx, "shows", str("kids"), "an admin"); err != nil {
		t.Fatal(err)
	}
	all, err := st.Libraries(ctx, "kids")
	if err != nil || len(all) != 1 {
		t.Fatalf("kids: %v %v", all, err)
	}
	if l := all[0]; !l.First || len(l.Folders) != 1 || !l.Folders[0].Default || l.ScanMode != "schedule" || l.ScanInterval != 7 {
		t.Errorf("kids is %+v, want the default folder alone and its own scan mode", l)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraryfolders WHERE library_id = 'shows'`); n != 0 {
		t.Errorf("the deleted library has %d folders", n)
	}
	storetest.AddItem(t, st, "s2", "series", "Another Show", "")
	if got := libraryOf(t, st, "s2"); got != "kids" {
		t.Errorf("the next series is in %q, want kids", got)
	}
	// One that is not the first hands nothing on.
	if _, err := st.DeleteLibrary(ctx, "films", str("movies"), "an admin"); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraryfolders WHERE library_id = 'movies'`); n != 1 {
		t.Errorf("movies has %d folders, want its own", n)
	}
}
