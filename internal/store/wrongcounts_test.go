package store_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"testing"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C52: migration 095 gives each role to the numbers what it may do to the
// titles, and applied again keeps the numbers.
func TestKC52Migration095GivesTheTitlesRolesTheNumbers(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	if err := st.SetWrongCount(ctx, "m1", store.WrongCount{Count: 2, Seq: 1, Said: store.MatchSaid{Owner: "m1"}}); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	tag := hex.EncodeToString(b)
	may := map[string]string{"Reader-": "SELECT", "changer_": "SELECT, UPDATE", "writer_": "SELECT, INSERT, UPDATE, DELETE", "other_": ""}
	for role, rights := range may {
		role += tag
		storetest.Exec(t, st, `CREATE ROLE "`+role+`"`)
		t.Cleanup(func() {
			storetest.Exec(t, st, `DROP OWNED BY "`+role+`"`)
			storetest.Exec(t, st, `DROP ROLE "`+role+`"`)
		})
		if rights != "" {
			storetest.Exec(t, st, `GRANT `+rights+` ON com_nalet_katalog_items TO "`+role+`"`)
		}
	}
	storetest.Exec(t, st, migrations.WrongCounts)
	for role := range may {
		const each = `SELECT concat_ws(' ', has_table_privilege($1, $2, 'SELECT'), has_table_privilege($1, $2, 'INSERT'),
			has_table_privilege($1, $2, 'UPDATE'), has_table_privilege($1, $2, 'DELETE'))`
		var titles, numbers string
		if err := st.Pool().QueryRow(ctx, each, role+tag, "com_nalet_katalog_items").Scan(&titles); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool().QueryRow(ctx, each, role+tag, "com_nalet_katalog_wrongcounts").Scan(&numbers); err != nil {
			t.Fatal(err)
		}
		if numbers != titles {
			t.Errorf("%s may to the numbers %s, to the titles %s", role, numbers, titles)
		}
	}
	if got := fmt.Sprint(storetest.Count(t, st, `SELECT count FROM com_nalet_katalog_wrongcounts WHERE item_id = 'm1'`)); got != "2" {
		t.Errorf("after the migration again %s say it", got)
	}
}
