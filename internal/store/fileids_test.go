package store_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C11 of the specification: where the ids of a details file take the
// place of a film's match, its age rating goes and its series of films is that
// of the film it was, in the transaction that does it.
func TestLC11ReplacingAMatchByAFilesIDs(t *testing.T) {
	const id = "01d00000-0000-4000-8000-000000000001"
	st := storetest.Open(t)
	ctx := context.Background()
	if err := st.EnsureFilmSeries(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, st, id, "movie", "Film", "")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET min_age = 18, certification = '18' WHERE id = $1`, id)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby) VALUES
		(gen_random_uuid()::varchar, $1, 'tmdb', '10', 'file'), (gen_random_uuid()::varchar, $1, 'tvdb', '7', 'file'),
		(gen_random_uuid()::varchar, $1, $2, '900', NULL)`, id, store.FilmSeriesSource)

	if err := pgx.BeginFunc(ctx, st.Pool(), func(tx pgx.Tx) error {
		return st.ReplaceFileIDs(ctx, tx, id, "movie", map[string]string{"tmdb": "11"})
	}); err != nil {
		t.Fatal(err)
	}
	ids, err := store.ExternalIDsSetBy(ctx, st.Pool(), id)
	if err != nil || len(ids) != 1 || ids["tmdb"] != (store.SetBy{ID: "11", By: store.ByDetails}) {
		t.Errorf("its ids: %v %v", ids, err)
	}
	var rematch, rated bool
	if err := st.Pool().QueryRow(ctx, `SELECT rematch, min_age IS NOT NULL OR certification IS NOT NULL
		FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&rematch, &rated); err != nil || !rematch || rated {
		t.Errorf("matched again %v, rated %v (%v)", rematch, rated, err)
	}
	if other, err := st.MatchedToOther(ctx, id); err != nil || !other {
		t.Errorf("its series of films is taken for the new film's (%v)", err)
	}
}
