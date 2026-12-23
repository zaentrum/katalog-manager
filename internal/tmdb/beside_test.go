package tmdb

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C9 of the specification: what a title's details file gives,
// enrichment leaves as it is. Every title here is made up.

const (
	besideFilm = "b1b1b1b1-0000-4000-8000-000000000001"
	besideShow = "b2b2b2b2-0000-4000-8000-000000000002"
	besideEp   = "b3b3b3b3-0000-4000-8000-000000000003"
)

func besideCatalog(t *testing.T) (*store.Store, *fakeTMDB, *Service) {
	t.Helper()
	st := storetest.Open(t)
	for id, typ := range map[string]string{besideFilm: "movie", besideShow: "series", besideEp: "episode"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle)
			VALUES ($1, $2, 'Scanned Name', 'scanned name')`, id, typ)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET parent_id = $1, seasonnumber = 1, episodenumber = 2 WHERE id = $2`,
		besideShow, besideEp)
	f := newFakeTMDB(t)
	f.movie(10, "Matched Film")
	f.details("movie/10", map[string]any{"genres": []string{"Matched"}, "vote_average": 6.0, "tagline": "A tagline."})
	f.tv(20, "Matched Show")
	f.details("tv/20", map[string]any{"genres": []string{"Matched"}, "vote_average": 6.0})
	f.episode(20, 1, 2, 2012, "Matched Episode", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('x1', $1, 'tmdb', '10'), ('x2', $2, 'tmdb', '20')`, besideFilm, besideShow)
	return st, f, newTestService(t, st, f, "en")
}

// gives keeps a record of the item's details file that gave g.
func gives(t *testing.T, st *store.Store, id string, g details.Gave) {
	t.Helper()
	if _, err := st.PutDetails(context.Background(), id, []store.SidecarFile{{ItemID: id, Role: store.SidecarDetails,
		Path: "/films/" + id + ".nfo", Readable: true, Gave: g}}, nil); err != nil {
		t.Fatal(err)
	}
}

func holds(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	return column(t, st, `SELECT concat_ws('|', title, sorttitle, COALESCE(year::text, '-'), COALESCE(description, '-'),
		COALESCE(rating::text, '-'), COALESCE(tagline, '-')) FROM com_nalet_katalog_items WHERE id = $1`, id) +
		" / " + genresOf(t, st, id)
}

var everything = details.Gave{Title: "From The File", Year: ptrTo(int32(1960)), Description: "The file's words.",
	Genres: []string{"Filed"}, Rating: ptrTo(9.0)}

func ptrTo[T any](v T) *T { return &v }

func enrichBeside(t *testing.T, s *Service, id string) {
	t.Helper()
	if status, message, err := s.EnrichOne(context.Background(), id); err != nil || status != statusDone {
		t.Fatalf("enrichment of %s: %s %s %v", id, status, message, err)
	}
}

func TestLC9EnrichmentLeavesWhatTheFileGives(t *testing.T) {
	st, _, s := besideCatalog(t)
	for _, id := range []string{besideFilm, besideShow, besideEp} {
		g := everything
		if id == besideEp {
			g.Genres = []string{"Filed"}
		}
		gives(t, st, id, g)
		enrichBeside(t, s, id)
		tagline := "-"
		if id == besideFilm {
			tagline = "A tagline."
		}
		want := "From The File|from the file|1960|The file's words.|9.0|" + tagline + " / Filed"
		if got := holds(t, st, id); got != want {
			t.Errorf("%s holds %q, want %q", id, got, want)
		}
	}
	// A re-match leaves them too, the genres included.
	if _, _, err := s.IdentifyOne(context.Background(), besideFilm, "", ptrTo(int64(10))); err != nil {
		t.Fatal(err)
	}
	if got, want := holds(t, st, besideFilm), "From The File|from the file|1960|The file's words.|9.0|A tagline. / Filed"; got != want {
		t.Errorf("after a re-match: %q, want %q", got, want)
	}
}

// A file that gives some fields leaves the others to enrichment.
func TestLC9EnrichmentGivesTheFieldsTheFileDoesNot(t *testing.T) {
	st, _, s := besideCatalog(t)
	gives(t, st, besideFilm, details.Gave{Description: "The file's words."})
	enrichBeside(t, s, besideFilm)
	if got, want := holds(t, st, besideFilm), "Matched Film|matched film|2020|The file's words.|6.0|A tagline. / Matched"; got != want {
		t.Errorf("holds %q, want %q", got, want)
	}
}

// Once the file is gone the fields are enrichment's again, and the genres it
// gave are replaced by the match's; an episode's match has none.
func TestLC9EnrichmentAfterAFileWent(t *testing.T) {
	ctx := context.Background()
	st, _, s := besideCatalog(t)
	for _, id := range []string{besideFilm, besideShow, besideEp} {
		gives(t, st, id, everything)
		if _, err := st.PutDetails(ctx, id, nil, []string{"/films/" + id + ".nfo"}); err != nil {
			t.Fatal(err)
		}
	}
	s.EnrichAfterFile(ctx, besideFilm)
	s.EnrichAfterFile(ctx, besideShow)
	s.EnrichAfterFile(ctx, besideEp)
	for id, want := range map[string]string{
		besideFilm: "Matched Film|matched film|2020|About Matched Film|6.0|A tagline. / Matched",
		besideShow: "Matched Show|matched show|2021|About Matched Show|6.0|- / Matched",
		besideEp:   "Matched Episode|matched episode|2021|About Matched Episode|9.0|- / ",
	} {
		if got := holds(t, st, id); got != want {
			t.Errorf("%s holds %q, want %q", id, got, want)
		}
	}
}

// Without the genres being a file's or set by hand, a refresh adds to them as
// before.
func TestLC9ARefreshStillAddsGenres(t *testing.T) {
	ctx := context.Background()
	st, _, s := besideCatalog(t)
	if err := st.SetItemGenres(ctx, besideFilm, []string{"Kept"}); err != nil {
		t.Fatal(err)
	}
	// As one a match gave: nothing says an admin set it.
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_handfields`)
	s.EnrichAfterFile(ctx, besideFilm)
	if got := genresOf(t, st, besideFilm); got != "Kept | Matched" {
		t.Errorf("genres %q", got)
	}
}

// With scan.sidecars off enrichment replaces the file's values, its genres
// included, and the file is read again once it is on.
func TestLC9TheSettingOffGivesEnrichmentItsWayBack(t *testing.T) {
	st, _, s := besideCatalog(t)
	gives(t, st, besideFilm, everything)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_sidecarfiles SET modifiedat = now()`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('s9', $1, 'off')`,
		library.SettingScanSidecars)
	enrichBeside(t, s, besideFilm)
	if got, want := holds(t, st, besideFilm), "Matched Film|matched film|2020|About Matched Film|6.0|A tagline. / Matched"; got != want {
		t.Errorf("holds %q, want %q", got, want)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_sidecarfiles WHERE modifiedat IS NULL`); n != 1 {
		t.Error("the file is not to be read again")
	}
}

// Without migration 071 enrichment writes as before.
func TestLC9EnrichmentWithoutTheMigration(t *testing.T) {
	st, _, s := besideCatalog(t)
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_sidecarfiles, com_nalet_katalog_handfields, com_nalet_katalog_beforefiles,
		com_nalet_katalog_genresgone`)
	enrichBeside(t, s, besideFilm)
	if got, want := holds(t, st, besideFilm), "Matched Film|matched film|2020|About Matched Film|6.0|A tagline. / Matched"; got != want {
		t.Errorf("holds %q, want %q", got, want)
	}
}
