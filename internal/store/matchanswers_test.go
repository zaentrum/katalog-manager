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

// K.C50: what a role may do to the titles it may do to the answers, as to their
// matches; and the migration again keeps the answers.
func TestKC50WhoReadsTheTitlesReadsTheAnswers(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('x1', 'm1', 'tmdb', '7')`)
	of, err := st.MatchChecksOf(ctx, []string{"m1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AnswerMatch(ctx, "m1", of["m1"].Seen, store.AnswerRight); err != nil {
		t.Fatal(err)
	}
	tag := make([]byte, 6)
	if _, err := rand.Read(tag); err != nil {
		t.Fatal(err)
	}
	may := map[string]string{"Reader-": "SELECT", "writer_": "SELECT, INSERT, UPDATE, DELETE", "other_": ""}
	for role, rights := range may {
		role += hex.EncodeToString(tag)
		storetest.Exec(t, st, `CREATE ROLE "`+role+`"`)
		t.Cleanup(func() {
			storetest.Exec(t, st, `DROP OWNED BY "`+role+`"`)
			storetest.Exec(t, st, `DROP ROLE "`+role+`"`)
		})
		if rights != "" {
			storetest.Exec(t, st, `GRANT `+rights+` ON com_nalet_katalog_items TO "`+role+`"`)
		}
	}
	storetest.Exec(t, st, migrations.MatchAnswers)
	for role, rights := range may {
		var reads, writes bool
		if err := st.Pool().QueryRow(ctx, `SELECT has_table_privilege($1, 'com_nalet_katalog_matchanswers', 'SELECT'),
			has_table_privilege($1, 'com_nalet_katalog_matchanswers', 'INSERT') AND has_table_privilege($1, 'com_nalet_katalog_matchanswers', 'UPDATE')
				AND has_table_privilege($1, 'com_nalet_katalog_matchanswers', 'DELETE')`, role+hex.EncodeToString(tag)).Scan(&reads, &writes); err != nil {
			t.Fatal(err)
		}
		if got, want := fmt.Sprint(reads, writes), fmt.Sprint(rights != "", len(rights) > 6); got != want {
			t.Errorf("one who may %q the titles reads and writes the answers: %s, want %s", rights, got, want)
		}
	}
	if answers, err := store.MatchAnswersOf(ctx, st.Pool(), []string{"m1"}); err != nil || answers["m1"].Answer != store.AnswerRight {
		t.Errorf("after the migration again: %v, %v", answers, err)
	}
}
