package tmdb

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// discovered runs EnrichDiscovered of the item and returns its status.
func discovered(t *testing.T, s *Service, id, source string) string {
	t.Helper()
	status, msg, err := s.EnrichDiscovered(context.Background(), id, source)
	if err != nil {
		t.Fatalf("EnrichDiscovered(%s, %s) = %s %q %v", id, source, status, msg, err)
	}
	return status
}

// card is what a lookup would overwrite of an item.
func card(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return column(t, st, `SELECT concat_ws(' / ', title, year, description, rating) FROM com_nalet_katalog_items WHERE id = $1`, id) +
		" || " + genresOf(t, st, id) +
		" || " + column(t, st, `SELECT kind || ' ' || url FROM com_nalet_katalog_itemartwork WHERE item_id = $1`, id)
}

// lookedUpThenEdited is a film looked up, then corrected by hand.
func lookedUpThenEdited(t *testing.T, st *store.Store, f *fakeTMDB, s *Service) {
	t.Helper()
	addTitle(t, st, rematchFilm, "movie", "Spring", 100)
	f.movie(100, "The Reference Title")
	f.details("movie/100", map[string]any{"genres": []string{"Comedy"}, "poster_path": "/p.jpg", "vote_average": 4.0})
	f.image("/p.jpg", []byte("poster"))
	enrich(t, s, rematchFilm)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Spring', year = 1999, description = 'By hand', rating = 9.0
		WHERE id = $1`, rematchFilm)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, rematchFilm)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemartwork SET url = 'by-hand.jpg' WHERE item_id = $1`, rematchFilm)
}

// The event of a scan or an ingest, read after its title was looked up, leaves
// the title as it is, asks TMDB nothing and answers done, so that it goes on;
// a title corrected by hand and a locked one alike.
func TestADiscoveredTitleLookedUpSinceIsLeftAsItIs(t *testing.T) {
	for _, locked := range []bool{false, true} {
		st := storetest.Open(t)
		f := newFakeTMDB(t)
		s := newTestService(t, st, f, "en-US")
		lookedUpThenEdited(t, st, f, s)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = $2 WHERE id = $1`, rematchFilm, locked)
		before, asked := card(t, st, rematchFilm), len(f.requests)
		for _, source := range []string{"scan", "ingest"} {
			if got := discovered(t, s, rematchFilm, source); got != statusDone {
				t.Errorf("locked %v, %s: %s, want done", locked, source, got)
			}
		}
		if got := card(t, st, rematchFilm); got != before {
			t.Errorf("locked %v: the title changed\n got  %s\n want %s", locked, got, before)
		}
		if n := len(f.requests) - asked; n != 0 {
			t.Errorf("locked %v: TMDB was asked %d times", locked, n)
		}
	}
}

// A title no lookup has finished for is looked up, whatever its step says
// short of done.
func TestADiscoveredTitleNotLookedUpYetIsLookedUp(t *testing.T) {
	for _, step := range []string{"", "pending", "in_progress", "failed", "skipped"} {
		st := storetest.Open(t)
		f := newFakeTMDB(t)
		s := newTestService(t, st, f, "en-US")
		addTitle(t, st, rematchFilm, "movie", "Spring", 100)
		f.movie(100, "The Reference Title")
		if step != "" {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
				VALUES ('t', $1, 'tmdb', $2)`, rematchFilm, step)
		}
		if got := discovered(t, s, rematchFilm, "scan"); got != statusDone {
			t.Errorf("step %q: %s, want done", step, got)
		}
		if got := column(t, st, `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, rematchFilm); got != "The Reference Title" {
			t.Errorf("step %q: titled %q, want it looked up", step, got)
		}
	}
}

// A retry is asked for: it looks up a title whose step is done too.
func TestARetryLooksUpAgain(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	lookedUpThenEdited(t, st, f, s)
	if got := discovered(t, s, rematchFilm, "retry"); got != statusDone {
		t.Errorf("a retry: %s, want done", got)
	}
	if got := column(t, st, `SELECT title FROM com_nalet_katalog_items WHERE id = $1`, rematchFilm); got != "The Reference Title" {
		t.Errorf("titled %q after a retry, want it looked up", got)
	}
}

// Only an item that is not there is not found: a read that fails is an error.
func TestAnItemThatCannotBeReadIsNoItemNotFound(t *testing.T) {
	st := storetest.Open(t)
	s := newTestService(t, st, newFakeTMDB(t), "en-US")
	ctx := context.Background()
	if status, msg, err := s.EnrichOne(ctx, "nobody"); err != nil || status != statusFailed || msg != "item not found" {
		t.Errorf("an item that is not there: %s %q %v", status, msg, err)
	}
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items RENAME TO items_away`)
	if status, msg, err := s.EnrichOne(ctx, "nobody"); err == nil || status != "" {
		t.Errorf("an item that cannot be read: %s %q %v, want an error", status, msg, err)
	}
	if status, msg, err := s.IdentifyOne(ctx, "nobody", "", nil); err == nil || status != "" {
		t.Errorf("identified: %s %q %v, want an error", status, msg, err)
	}
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_itemprocessingsteps RENAME TO steps_away`)
	if status, msg, err := s.EnrichDiscovered(ctx, "nobody", "scan"); err == nil || status != "" {
		t.Errorf("a step that cannot be read: %s %q %v, want an error", status, msg, err)
	}
}

// The key is the environment's, or the setting's; a setting that cannot be
// read is no answer. A lookup without a key is an error, which holds its
// event.
func TestHasKeySaysWhenItCannotTell(t *testing.T) {
	st := storetest.Open(t)
	s := newTestService(t, st, newFakeTMDB(t), "en-US")
	ctx := context.Background()
	if there, err := s.HasKey(ctx); !there || err != nil {
		t.Errorf("a key in the environment: %v %v", there, err)
	}
	s.cfg.TMDBAPIKey = ""
	if there, err := s.HasKey(ctx); there || err != nil {
		t.Errorf("no key: %v %v", there, err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('k', 'tmdb.api_key', '  ')`)
	if there, err := s.HasKey(ctx); there || err != nil {
		t.Errorf("a blank setting: %v %v", there, err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_settings SET valuetext = 'a-token'`)
	if there, err := s.HasKey(ctx); !there || err != nil {
		t.Errorf("a key in the setting: %v %v", there, err)
	}
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_settings RENAME TO settings_away`)
	if there, err := s.HasKey(ctx); there || err == nil {
		t.Errorf("a setting that cannot be read: %v %v, want an error", there, err)
	}
}

// A lookup for a discovered event without a key is an error, not a title
// skipped.
func TestADiscoveredTitleWithoutAKeyIsAnError(t *testing.T) {
	st := storetest.Open(t)
	s := newTestService(t, st, newFakeTMDB(t), "en-US")
	s.tmdb.key = func() string { return "" }
	addTitle(t, st, rematchFilm, "movie", "Spring", 100)
	if status, msg, err := s.EnrichDiscovered(context.Background(), rematchFilm, "scan"); err == nil || status != "" {
		t.Errorf("without a key: %s %q %v, want an error", status, msg, err)
	}
}
