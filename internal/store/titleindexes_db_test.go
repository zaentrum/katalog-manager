package store_test

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// fromKey is an index condition on a list's key in a plan.
var fromKey = regexp.MustCompile(`Index Cond: \(+COALESCE`)

// Migration 067 builds its indexes, again is a no-op, and builds again one a
// build cut short left invalid; a page of the order the list opens in, and of
// the order by title, is read from its index, the first and one after a
// cursor.
func TestTitleIndexes(t *testing.T) {
	st := openTitles(t)
	titlesToFilter(t, st)
	ctx := context.Background()
	var said []string
	logf := func(format string, args ...any) { said = append(said, format) }
	ready := func() bool {
		t.Helper()
		ok, err := st.TitleIndexesReady(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	ensure := func() {
		t.Helper()
		if err := st.EnsureTitleIndexes(ctx, logf); err != nil {
			t.Fatal(err)
		}
	}
	if ready() {
		t.Fatal("ready without its indexes")
	}
	ensure()
	ensure()
	if !ready() || len(said) != 2 {
		t.Fatalf("after two runs: ready %v, said %v", ready(), said)
	}
	storetest.Exec(t, st, `UPDATE pg_index SET indisvalid = false WHERE indexrelid = to_regclass('idx_items_title_order')`)
	if ready() {
		t.Fatal("ready with an invalid index")
	}
	said = nil
	ensure()
	if !ready() || len(said) != 2 || !strings.Contains(said[0], "dropped") {
		t.Fatalf("an invalid index: ready %v, said %v", ready(), said)
	}

	for index, o := range map[string]store.TitleOrder{
		"idx_items_title_added": {},
		"idx_items_title_order": {Sort: store.TitlesByTitle},
	} {
		after := *page(t, st, store.TitleFilter{}, o, 2, "").NextCursor
		for _, cursor := range []string{"", after} {
			plan, err := st.ExplainTitles(ctx, store.TitleFilter{}, o, 2, cursor)
			if err != nil {
				t.Fatal(err)
			}
			// After a cursor the index is read from the cursor's key on.
			if !strings.Contains(plan, index) || cursor != "" && !fromKey.MatchString(plan) {
				t.Errorf("%q, after %q, is not read from %s:\n%s", o.Sort, cursor, index, plan)
			}
		}
	}
}
