package store_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func setDescribed(t *testing.T, st *store.Store, id string, on bool) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), st.Pool(), func(tx pgx.Tx) error {
		return store.SetDescribed(context.Background(), tx, id, on)
	}); err != nil {
		t.Fatal(err)
	}
}

// K.C8: a title described by hand is neither matched nor not matched, in the
// pages and in the CSV, and an episode is as its series.
func TestKC8TheListsKnowWhoIsDescribedByHand(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	setDescribed(t, st, "m2", true)
	setDescribed(t, st, "s2", true)
	setDescribed(t, st, "m1", true)
	setDescribed(t, st, "m1", false)
	for match, want := range map[string]string{store.MatchMatched: "e1 e2 m1 s1", store.MatchNotMatched: "", store.MatchByHand: "e3 m2 s2"} {
		f := store.TitleFilter{Match: match}
		p := page(t, st, f, store.TitleOrder{}, 200, "")
		got := pageIDs(p)
		slices.Sort(got)
		if !slices.Equal(got, strings.Fields(want)) || p.Total != int32(len(got)) {
			t.Errorf("%s: %v of %d, want %q", match, got, p.Total, want)
		}
		all := records(t, st, f, store.TitleOrder{})
		for _, r := range all {
			if r.Match == nil || *r.Match != match {
				t.Errorf("the CSV says %v of %s", r.Match, r.ID)
			}
		}
		if len(all) != len(got) {
			t.Errorf("%s: %d in the CSV, %d on the pages", match, len(all), len(got))
		}
	}
}

// K.C8: a match of any writer ends it, also of a server that does not know it;
// an id beside it, or one of the file's, does not. The migration made again
// changes nothing.
func TestKC8AnIdByHandEndsIt(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	storetest.Exec(t, st, migrations.DescribedByHand)
	for _, c := range []struct {
		source, by string
		still      bool
	}{{"tmdb", "person", false}, {"tmdb", "details", true}, {"imdb", "person", true}} {
		setDescribed(t, st, "s2", true)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby) VALUES ('n', 's2', $1, '7', $2)`,
			c.source, c.by)
		if is, err := store.DescribedByHand(context.Background(), st.Pool(), "s2"); err != nil || is != c.still {
			t.Errorf("an id of %s by %s: described %v %v, want %v", c.source, c.by, is, err, c.still)
		}
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE id = 'n'`)
	}
}
