package rest

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A film in a collection of a series of films stays in it as it is handed over,
// by whatever ids, until it is looked up by them: the collection keeps its id.
// That it is another film than the one it was is noted where it is.
func TestAFilmHandedOverStaysInItsSeriesUntilItIsLookedUp(t *testing.T) {
	ctx := context.Background()
	for what, c := range map[string]struct {
		identity map[string]any
		ids      string
		other    bool
	}{
		"by its IMDb id alone":     {map[string]any{"imdb": "tt0000012"}, "imdb tt0000012 handover, tmdb-collection 900 file", true},
		"by the TMDB id it has":    {map[string]any{"tmdb": "12"}, "tmdb 12 handover, tmdb-collection 900 file", false},
		"by another film's id":     {map[string]any{"tmdb": "13"}, "tmdb 13 handover, tmdb-collection 900 file", true},
		"by both ids of the other": {map[string]any{"tmdb": "13", "imdb": "tt0000013"}, "imdb tt0000013 handover, tmdb 13 handover, tmdb-collection 900 file", true},
	} {
		t.Run(what, func(t *testing.T) {
			f := newScanning(t, false)
			path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
			f.scan(t)
			id := f.titleOf(t, path)
			f.matched(t, id, "file", "tmdb", "12")
			storetest.AddItem(t, f.st, "a", "movie", "Film A", "")
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('ta', 'a', 'tmdb', '11')`)
			for item, n := range map[string]int64{id: 12, "a": 11} {
				if _, kept, err := f.st.KeepFilmSeries(ctx, item, n, "900", nil); err != nil || !kept {
					t.Fatal(kept, err)
				}
			}
			made, err := f.st.SettleFilmSeries(ctx, "900", &store.FilmSeriesDetails{Name: "The Nine"})
			if err != nil || !made.Made {
				t.Fatal(made, err)
			}

			if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Film", "year": 2023,
				"identity": c.identity}); code != 200 || answer["itemId"] != id || answer["notTakenOver"] != nil {
				t.Fatalf("%d %v", code, answer)
			}
			if got := f.idsBy(t, id); got != c.ids {
				t.Errorf("its ids: %s, want %s", got, c.ids)
			}
			if other, err := f.st.MatchedToOther(ctx, id); err != nil || other != c.other {
				t.Errorf("noted as another film: %v %v, want %v", other, err, c.other)
			}
			// What a pass does while TMDB does not answer.
			if err := f.st.ForgetOldFilmSeries(ctx); err != nil {
				t.Fatal(err)
			}
			if off, _, err := f.st.UnsettledSeries(ctx); err != nil || len(off) != 0 {
				t.Errorf("collections to settle: %v %v", off, err)
			}
			if out, err := f.st.SettleFilmSeries(ctx, "900", nil); err != nil || out.Removed || out.Collection != made.Collection {
				t.Errorf("the collection: %+v %v, want %s", out, err, made.Collection)
			}
		})
	}
}

// The id of a film's series of films is no id of the film: one that has no other
// is handed over as one without any.
func TestAFilmsSeriesIsNoIDOfIt(t *testing.T) {
	f := newScanning(t, false)
	path := f.file(t, "movies/Film (2024)/Film (2024).mkv")
	f.scan(t)
	id := f.titleOf(t, path)
	f.matched(t, id, "", "tmdb-collection", "900")
	if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "The Film", "year": 2023,
		"identity": map[string]any{"tmdb": "13"}}); code != 200 || answer["itemId"] != id || answer["notTakenOver"] != nil {
		t.Fatalf("%d %v", code, answer)
	}
	if got := f.idsBy(t, id); got != "tmdb 13 handover, tmdb-collection 900" {
		t.Errorf("its ids: %s", got)
	}
}
