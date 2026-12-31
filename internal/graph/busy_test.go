package graph

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// rowsRemover removes an item's rows alone.
type rowsRemover struct{ st *store.Store }

func (r rowsRemover) RemoveItem(ctx context.Context, id string, _, _ bool, _ string) (RemoveResult, error) {
	n, err := r.st.DeleteItems(ctx, []string{id}, store.Deletion{By: "an admin"})
	return RemoveResult{Deleted: n > 0, ItemsRemoved: int32(n)}, err
}

func (r rowsRemover) RemoveExpecting(ctx context.Context, id string, files, packages bool, reason string, _ int32) (RemoveResult, error) {
	return r.RemoveItem(ctx, id, files, packages, reason)
}

func (r rowsRemover) RemoveAsked(ctx context.Context, id string, files, packages bool, reason string, _ *int32, _ store.MatchAsk) (RemoveResult, error) {
	return r.RemoveItem(ctx, id, files, packages, reason)
}

func (rowsRemover) PreviewRemoval(context.Context, string) (RemovalPreview, error) {
	return RemovalPreview{}, nil
}

// Change L.C3 of the specification: a write of titles the database gave up
// three times is refused with a code and a sentence, not the database's words.
func TestLC3ABusyCatalogIsSaidInASentence(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	storetest.AddItem(t, st, "s1", "series", "A Show", "")
	storetest.AddItem(t, st, "s1e1", "episode", "One", "s1")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('kids', 'Kids', 'shows')`)
	storetest.Deadlocks(t, st, 1000)
	call := librariesAPIWith(t, st, Services{Remover: rowsRemover{st}})
	for _, m := range []string{
		`moveTitles(itemIds: ["s1"], library: "kids")`,
		`deleteLibrary(id: "shows", moveTitlesTo: "kids")`,
		`updateItem(id: "s1e1", input: { episodeNumber: 2 }) { id }`,
		`updateItem(id: "s1e1", input: { parentId: "s1" }) { id }`,
		`deleteItem(id: "s1e1") { deleted }`,
		`deleteItem(id: "s1e1", expectedEpisodes: 1) { deleted }`,
	} {
		if _, no := call(`mutation { ` + m + ` }`); no != "CATALOG_BUSY The catalog is busy. Nothing was changed. Try again." {
			t.Errorf("%s: %q", m, no)
		}
	}
}
