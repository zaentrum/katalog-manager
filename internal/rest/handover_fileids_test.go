package rest

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C11 of the specification and the hand-over: a details file beside
// one title that names another's id gives it nothing to be found by, and an id
// a file gave stands in the way of a hand-over's id of its own source alone.

const (
	olderTitle = "01d00000-0000-4000-8000-000000000001"
	newerTitle = "0e000000-0000-4000-8000-000000000002"
)

// aMatched is a title a scan made and enrichment matched to tmdb by its file's
// name.
func aMatched(t *testing.T, f *ingester, id, typ, title, created, tmdb string) {
	t.Helper()
	storetest.AddItem(t, f.st, id, typ, title, "")
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET createdat = $2, namedby = 'file' WHERE id = $1`, id, created)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2, 'file')`, id, tmdb)
}

func (f *ingester) playing(t *testing.T, id, rel string) string {
	t.Helper()
	p := f.file(t, rel)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, sizebytes)
		VALUES (gen_random_uuid()::varchar, $1, $2, true, 100)`, id, p)
	return p
}

// scannedBeside has the catalog take what a details file beside the title gives,
// as a scan does.
func (f *ingester) scannedBeside(t *testing.T, id string, ids map[string]string) {
	t.Helper()
	now := time.Now()
	if _, err := f.st.PutDetails(t.Context(), id, []store.SidecarFile{{Role: store.SidecarDetails, Path: "/films/" + id + ".nfo",
		Size: 1, Modified: &now, Readable: true, Gave: details.Gave{IDs: ids}}}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAHandOverBesideAFileThatNamesAnothersID(t *testing.T) {
	t.Run("a better file of the film", func(t *testing.T) {
		f := newIngester(t, false)
		aMatched(t, f, olderTitle, "movie", "Other Film", "2026-01-01", "99")
		aMatched(t, f, newerTitle, "movie", "Film", "2026-06-01", "10")
		f.playing(t, olderTitle, "Other Film/Other Film.mkv")
		f.playing(t, newerTitle, "Film/Film.mkv")
		f.scannedBeside(t, olderTitle, map[string]string{"tmdb": "10"})
		_, answer := f.ingest(t, map[string]any{"path": f.file(t, "Film better/Film.mkv"), "type": "movie", "title": "Film",
			"identity": map[string]any{"tmdb": "10"}})
		if answer["itemId"] != newerTitle {
			t.Errorf("the film's better file is answered with %v, want the film %s", answer, newerTitle)
		}
		if got := externalIDs(t, f.st, olderTitle); got != "tmdb 99" {
			t.Errorf("the other film's ids: %q", got)
		}
	})
	t.Run("a film the library has not", func(t *testing.T) {
		f := newIngester(t, false)
		aMatched(t, f, olderTitle, "movie", "Other Film", "2026-01-01", "99")
		f.playing(t, olderTitle, "Other Film/Other Film.mkv")
		f.scannedBeside(t, olderTitle, map[string]string{"tmdb": "10"})
		code, answer := f.ingest(t, map[string]any{"path": f.file(t, "Film/Film.mkv"), "type": "movie", "title": "Film",
			"identity": map[string]any{"tmdb": "10"}})
		if code != http.StatusOK || answer["created"] != true || answer["itemId"] == olderTitle {
			t.Errorf("the film is handed over as %d %v, want a title of its own", code, answer)
		}
	})
	t.Run("episodes of a show", func(t *testing.T) {
		f := newIngester(t, false)
		aMatched(t, f, olderTitle, "series", "Other Show", "2026-01-01", "99")
		aMatched(t, f, newerTitle, "series", "Show", "2026-06-01", "10")
		const e1 = "e1000000-0000-4000-8000-000000000001"
		storetest.AddItem(t, f.st, e1, "episode", "Other pilot", "")
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET parent_id = $2, seasonnumber = 1, episodenumber = 1 WHERE id = $1`,
			e1, olderTitle)
		f.playing(t, e1, "Other Show/S01E01.mkv")
		f.scannedBeside(t, olderTitle, map[string]string{"tmdb": "10"})
		for episode, rel := range map[int]string{1: "Show/S01E01.mkv", 2: "Show/S01E02.mkv"} {
			code, answer := f.ingest(t, episodeBody(f.file(t, rel), "Show", map[string]any{"tmdb": "10"}, 1, episode))
			if code != http.StatusOK || answer["seriesId"] != newerTitle || answer["itemId"] == e1 {
				t.Errorf("episode %d: %d %v, want an episode of the show %s", episode, code, answer, newerTitle)
			}
		}
	})
}

func TestAHandOverBesideAFilesTVDB(t *testing.T) {
	for name, c := range map[string]struct {
		identity map[string]any
		ids      string
		why      string
	}{
		"other sources":  {map[string]any{"tmdb": "10", "imdb": "tt0000010"}, "imdb tt0000010, tmdb 10, tvdb 7010", ""},
		"the file's own": {map[string]any{"tmdb": "10", "tvdb": "7011"}, "tvdb 7010", "which is tvdb 7010, not 7011"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newIngester(t, false)
			storetest.AddItem(t, f.st, olderTitle, "movie", "Film", "")
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET namedby = 'file' WHERE id = $1`, olderTitle)
			p := f.playing(t, olderTitle, "Film/Film.mkv")
			// What a look-up writes of a TheTVDB id TMDB knows nothing of.
			if err := pgx.BeginFunc(context.Background(), f.st.Pool(), func(tx pgx.Tx) error {
				_, err := f.st.GiveFileIDs(context.Background(), tx, olderTitle, "movie", map[string]string{"tvdb": "7010"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			code, answer := f.ingest(t, map[string]any{"path": p, "type": "movie", "title": "Film", "identity": c.identity})
			why, _ := answer["notTakenOver"].(string)
			if code != http.StatusOK || (why == "") != (c.why == "") || !strings.Contains(why, c.why) {
				t.Errorf("the hand-over: %d %v, want %q", code, answer, c.why)
			}
			if got := externalIDs(t, f.st, olderTitle); got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
		})
	}
}
