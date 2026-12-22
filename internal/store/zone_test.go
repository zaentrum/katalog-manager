package store_test

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// zurichDatabase makes a database of its own whose default time zone is
// Europe/Zurich, for itself and for the test's role in it, and returns its
// URL. It is dropped at the test's end.
func zurichDatabase(t *testing.T) *url.URL {
	t.Helper()
	dsn := os.Getenv(storetest.EnvURL)
	if dsn == "" {
		t.Skipf("set %s to run the tests that need PostgreSQL", storetest.EnvURL)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close(context.Background()) })
	name := fmt.Sprintf("katalog_zone_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	for _, q := range []string{
		"ALTER DATABASE " + name + " SET timezone = 'Europe/Zurich'",
		"ALTER ROLE CURRENT_USER IN DATABASE " + name + " SET timezone = 'Europe/Zurich'",
	} {
		if _, err := admin.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u
}

// Many columns have no zone and are read as UTC, so every connection is in
// UTC, whatever the database, its role or the URL says: the pool's, and one
// opened from the pool's configuration, as the search indexes' build does.
// What now() writes into such a column then reads back as that instant.
func TestEveryConnectionIsInUTC(t *testing.T) {
	base := zurichDatabase(t)
	ctx := context.Background()

	// The database's default is what a connection that asks for none has.
	plain, err := pgx.Connect(ctx, base.String())
	if err != nil {
		t.Fatal(err)
	}
	var zone string
	err = plain.QueryRow(ctx, "SHOW TimeZone").Scan(&zone)
	plain.Close(ctx)
	if err != nil || zone != "Europe/Zurich" {
		t.Fatalf("the test database's default zone is %q (%v), want Europe/Zurich", zone, err)
	}

	for _, tc := range []struct{ name, param, value string }{
		{name: "database and role default"},
		{"URL timezone", "timezone", "Europe/Zurich"},
		{"URL TimeZone", "TimeZone", "Europe/Zurich"},
		{"URL TIMEZONE", "TIMEZONE", "Europe/Zurich"},
		{"URL options", "options", "-c TimeZone=Europe/Zurich"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u := *base
			if tc.param != "" {
				q := u.Query()
				q.Set(tc.param, tc.value)
				u.RawQuery = q.Encode()
			}
			st, err := store.New(ctx, u.String(), "", "")
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			own, err := pgx.ConnectConfig(ctx, st.Pool().Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer own.Close(ctx)
			for what, q := range map[string]interface {
				QueryRow(context.Context, string, ...any) pgx.Row
			}{"the pool": st.Pool(), "a connection of its own": own} {
				var zone string
				var written time.Time
				if err := q.QueryRow(ctx, "SELECT current_setting('TimeZone'), now()::timestamp").Scan(&zone, &written); err != nil {
					t.Fatal(err)
				}
				if zone != "UTC" || time.Since(written).Abs() > time.Minute {
					t.Errorf("%s: zone %q, now() without a zone read as %v; want UTC and now", what, zone, written)
				}
			}
		})
	}
}
