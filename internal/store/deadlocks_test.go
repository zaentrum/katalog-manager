package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C3 of the specification: a write of titles that the database gave
// up as a deadlock is made again, three times at most.

func TestLC3AWriteGivenUpAsADeadlockIsMadeAgain(t *testing.T) {
	kids, season := "kids", "s1s1"
	number := int32(7)
	for _, c := range []struct {
		name string
		do   func(ctx context.Context, st *store.Store) (string, error)
		want string // what do answers
		made string // counts one once the write is made
	}{
		{"a move", func(ctx context.Context, st *store.Store) (string, error) {
			n, err := st.MoveTitles(ctx, []string{"s1"}, kids)
			return fmt.Sprint(n), err
		}, "1", `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 's1' AND library_id = 'kids'`},
		{"a library's delete", func(ctx context.Context, st *store.Store) (string, error) {
			n, err := st.DeleteLibrary(ctx, "shows", &kids, "an admin")
			return fmt.Sprint(n), err
		}, "1", `SELECT count(*) FROM com_nalet_katalog_libraries WHERE id = 'shows' AND deletedat IS NOT NULL`},
		{"a new number", func(ctx context.Context, st *store.Store) (string, error) {
			i, err := st.UpdateItem(ctx, "s1e1", store.ItemWrite{EpisodeNumber: &number})
			return fmt.Sprint(i != nil), err
		}, "true", `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 's1e1' AND episodenumber = 7`},
		{"a new parent", func(ctx context.Context, st *store.Store) (string, error) {
			i, err := st.UpdateItem(ctx, "e9", store.ItemWrite{ParentID: &season})
			return fmt.Sprint(i != nil), err
		}, "true", `SELECT count(*) FROM com_nalet_katalog_items WHERE id = 'e9' AND parent_id = 's1s1'`},
		{"a removal", func(ctx context.Context, st *store.Store) (string, error) {
			n, err := st.DeleteItems(ctx, []string{"s1e1"}, store.Deletion{By: "an admin"})
			return fmt.Sprint(n), err
		}, "1", `SELECT count(*) FROM com_nalet_katalog_deleteditems WHERE id = 's1e1'`},
	} {
		for deadlocks := 1; deadlocks <= 4; deadlocks++ {
			t.Run(fmt.Sprintf("%s after %d", c.name, deadlocks), func(t *testing.T) {
				st := showsAndFilms(t)
				storetest.Deadlocks(t, st, deadlocks)
				got, err := c.do(context.Background(), st)
				made := storetest.Count(t, st, c.made)
				if deadlocks < 3 {
					if err != nil || got != c.want || made != 1 {
						t.Errorf("it answered %s, %v, made %d times; want %s", got, err, made, c.want)
					}
					return
				}
				if !errors.Is(err, store.ErrBusy) || made != 0 {
					t.Errorf("it answered %v, made %d times; want it refused as busy", err, made)
				}
				if tries := storetest.Count(t, st, `SELECT last_value FROM deadlocks`); tries != 3 {
					t.Errorf("it was tried %d times, want 3", tries)
				}
			})
		}
	}
}
