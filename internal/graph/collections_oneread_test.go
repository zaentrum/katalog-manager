package graph

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An answer of a collection and its fingerprint are of one read: while a
// second admin changes it without pause, every answer (the collection, a row
// of the list, the answer of a change) counts, lists and names one state.
func TestACollectionIsAnsweredAsItWasAtOneMoment_L_C12(t *testing.T) {
	st := storetest.Open(t)
	withItemView(t, st)
	call := librariesAPI(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title)
		SELECT 'm' || n, 'movie', 'Film ' || n FROM generate_series(1, 40) n`)
	ctx := context.Background()
	made, err := st.CreateCollection(ctx, "Busy", nil, "a")
	if err != nil {
		t.Fatal(err)
	}
	id := made.ID
	var first []string
	for n := range 20 {
		first = append(first, "m"+strconv.Itoa(n+1))
	}
	if _, err := st.AddToCollection(ctx, id, first, "a", nil); err != nil {
		t.Fatal(err)
	}

	stop, done := make(chan struct{}), make(chan struct{})
	changes := 0
	go func() {
		defer close(done)
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			default:
			}
			other := "m" + strconv.Itoa(21+n%20)
			name := "Busy " + strconv.Itoa(n)
			for _, change := range []func() error{
				func() error { _, err := st.AddToCollection(ctx, id, []string{other}, "b", nil); return err },
				func() error { _, err := st.MoveInCollection(ctx, id, other, int32(n%20+1), "b", nil); return err },
				func() error { _, err := st.UpdateCollection(ctx, id, &name, nil, "b", nil); return err },
				func() error { _, err := st.RemoveFromCollection(ctx, id, other, "b", nil); return err },
			} {
				if err := change(); err != nil {
					t.Error("a change: ", err)
					return
				}
				changes++
			}
		}
	}()

	const of = `{ id name description madeBy titles items { id } fingerprint }`
	type answer struct {
		ID, Name, MadeBy, Fingerprint string
		Description                   *string
		Titles                        int
		Items                         []struct{ ID string }
	}
	wrong := map[string]int{}
	check := func(what string, a answer) {
		var ids []string
		for _, i := range a.Items {
			ids = append(ids, i.ID)
		}
		c := &store.Collection{ID: a.ID, Name: a.Name, Description: a.Description, MadeBy: strings.ToLower(a.MadeBy),
			TitleIDs: ids}
		if a.Titles != len(ids) {
			wrong[what+": a count its titles have not"]++
		}
		if a.Fingerprint != c.Fingerprint() {
			wrong[what+": a fingerprint of another state"]++
		}
	}
	for range 200 {
		var got struct {
			Collection, UpdateCollection answer
			Collections                  struct{ Rows []answer }
		}
		for _, q := range []string{
			`{ collection(id: "` + id + `") ` + of + ` collections { rows ` + of + ` } }`,
			`mutation { updateCollection(id: "` + id + `") ` + of + ` }`,
		} {
			data, no := call(q)
			if no != "" {
				t.Fatal(no)
			}
			if err := json.Unmarshal([]byte(data), &got); err != nil {
				t.Fatal(err)
			}
		}
		check("the collection", got.Collection)
		check("a row of the list", got.Collections.Rows[0])
		check("the answer of a change", got.UpdateCollection)
	}
	close(stop)
	<-done
	for what, n := range wrong {
		t.Errorf("%s: %d of 200", what, n)
	}
	if changes < 20 {
		t.Errorf("only %d changes were made meanwhile", changes)
	}
}
