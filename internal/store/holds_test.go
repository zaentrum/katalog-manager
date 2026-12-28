package store_test

import (
	"context"
	"errors"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A hold says who set it, holding what is held makes nobody its owner, and an
// automation releases only its own.
func TestAnAutomationReleasesOnlyItsOwnHold(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	storetest.AddItem(t, st, "e1", "episode", "Pilot", "s1")
	storetest.AddItem(t, st, "sn", "season", "Season 2", "s1")
	storetest.AddItem(t, st, "e2", "episode", "Second", "sn")
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")

	// held is each held item with whom it names: "-" for nobody.
	held := func() (out string) {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `SELECT COALESCE(string_agg(id || ':' || COALESCE(retireholdautomation, retireholdby, '-'),
			' ' ORDER BY id), '') FROM com_nalet_katalog_items WHERE retirehold`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	want := func(what, items string) {
		t.Helper()
		if got := held(); got != items {
			t.Errorf("%s: held %q, want %q", what, got, items)
		}
	}
	person := func(id string, hold bool) {
		t.Helper()
		if found, err := st.SetHold(ctx, id, hold, "person-1", ""); err != nil || !found {
			t.Fatalf("a person's hold of %s: %v %v", id, found, err)
		}
	}
	holds := func(a, id string) {
		t.Helper()
		if found, err := st.SetHold(ctx, id, true, a+" run r1", a); err != nil || !found {
			t.Fatalf("%s holds %s: %v %v", a, id, found, err)
		}
	}
	release := func(what, a, id string, refused bool) {
		t.Helper()
		err := st.ReleaseOwnHold(ctx, id, a)
		if refused != errors.Is(err, store.ErrNotItsHold) || (!refused && err != nil) {
			t.Errorf("%s: %v", what, err)
		}
	}
	const a, b = "ops.one", "ops.two"

	holds(a, "s1")
	want("a series", "e1:ops.one e2:ops.one s1:ops.one")
	holds(b, "s1")
	person("s1", true)
	want("holding what is held", "e1:ops.one e2:ops.one s1:ops.one")
	release("another automation", b, "s1", true)
	release("another automation, an episode", b, "e1", true)
	want("after another", "e1:ops.one e2:ops.one s1:ops.one")
	release("its own", a, "s1", false)
	want("released", "")
	release("nothing held", a, "s1", false)

	person("m1", true)
	holds(a, "m1")
	want("a person's stays the person's", "m1:person-1")
	release("a person's", a, "m1", true)
	want("after", "m1:person-1")
	person("m1", false)
	want("a person releases any", "")

	// A hold nobody is named for is no automation's.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = 'm1'`)
	release("a hold from before", a, "m1", true)
	person("m1", false)

	// A person's hold of the series covers its episodes, one an automation
	// held before it too.
	holds(a, "e1")
	person("s1", true)
	want("the series over an episode", "e1:ops.one e2:person-1 s1:person-1")
	release("an episode under a person's series", a, "e1", true)
	release("the series itself", a, "s1", true)
	want("after", "e1:ops.one e2:person-1 s1:person-1")
	person("s1", false)

	// Of a series with an episode somebody else holds, its own is released.
	person("e2", true)
	holds(a, "s1")
	release("its own part of a series", a, "s1", false)
	want("the person's episode stays", "e2:person-1")
	// Where nothing of it is its own while something is held, it is told.
	release("only another's below", a, "s1", true)
	person("s1", false)

	if err := st.ReleaseOwnHold(ctx, "nobody", a); !errors.Is(err, store.ErrNoItem) {
		t.Errorf("a title there is not: %v", err)
	}
	if found, err := st.SetHold(ctx, "nobody", true, "x", a); err != nil || found {
		t.Errorf("holding a title there is not: %v %v", found, err)
	}

	// A service from before clears the hold alone: the names go with it, so
	// its later hold is not taken for the automation's.
	holds(a, "m1")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET retirehold = false WHERE id = 'm1'`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = 'm1'`)
	want("released and held again by the old statement", "m1:-")
	release("after the old statement", a, "m1", true)
}
