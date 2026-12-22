package store

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// Change L.C7 of the specification: a version of PostgreSQL without a setting
// takes the statement that sets it, and the lock's connection opens there.
func TestLC7ASettingTheDatabaseDoesNotKnow(t *testing.T) {
	url := os.Getenv("KATALOG_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("KATALOG_TEST_DATABASE_URL")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	for name, sets := range map[string]int64{"idle_session_timeout": 1, "a_setting_of_a_later_version": 0} {
		if done, err := conn.Exec(ctx, setIfKnown, name, lockIdle); err != nil || done.RowsAffected() != sets {
			t.Errorf("%s: %v, %d rows", name, err, done.RowsAffected())
		}
	}
}
