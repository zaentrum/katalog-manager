package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// recorded has a record name the file at path.
func recorded(t *testing.T, st *store.Store, path string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title) VALUES (md5($1::text), 'movie', 'A Film')`, path)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
		VALUES (md5($1::text), md5($1::text), $1::text, true, 'primary')`, path)
}

func volumes(media string, more map[string]string) config.Config {
	return config.Config{Share: media, LibraryVolumes: more}
}

// A line the mounts contradict is put right as long as no record names a file at
// its place, and the log says so. With one record there the service does not
// start, says how many there are, and changes no line.
func TestL_C38_ALineNoRecordNeedsIsPutRight(t *testing.T) {
	for _, c := range []struct {
		name        string
		first, then config.Config
		kept, now   string // what the line put right was and is
		want        string
	}{
		{"a mistyped place", volumes("/srv/a", map[string]string{"fast": "/srv/fsat"}), volumes("/srv/a", map[string]string{"fast": "/srv/fast"}),
			"/srv/fsat", "/srv/fast", "fast=/srv/fast,media=/srv/a"},
		{"a mistyped name", volumes("/srv/a", map[string]string{"fats": "/srv/fast"}), volumes("/srv/a", map[string]string{"fast": "/srv/fast"}),
			"/srv/fast", "", "fast=/srv/fast,media=/srv/a"},
		{"another one above", volumes("/srv/a", map[string]string{"fast": "/srv/x/fast"}), volumes("/srv/a", map[string]string{"x": "/srv/x"}),
			"/srv/x/fast", "", "media=/srv/a,x=/srv/x"},
		{"the media volume elsewhere", volumes("/srv/a", nil), volumes("/srv/b", nil), "/srv/a", "/srv/b", "media=/srv/b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx, st := context.Background(), storetest.Open(t)
			if err := keepVolumes(ctx, st, c.first); err != nil {
				t.Fatal(err)
			}
			before := places(t, st)
			recorded(t, st, c.kept+"-beside/x.mkv") // which is no file of the volume

			recorded(t, st, c.kept+"/movies/x.mkv")
			var moved *store.VolumeMoved
			err := keepVolumes(ctx, st, c.then)
			if !errors.As(err, &moved) || moved.Records != 1 || moved.Kept != c.kept || moved.Now != c.now ||
				!strings.Contains(err.Error(), "1 of the catalog's records") || !strings.Contains(err.Error(), c.kept) {
				t.Errorf("with a record there: %v", err)
			}
			if got := places(t, st); got != before {
				t.Errorf("a refused start left %s, it was %s", got, before)
			}

			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_playbackassets WHERE path = $1`, c.kept+"/movies/x.mkv")
			said := logged(t, func() {
				if err := keepVolumes(ctx, st, c.then); err != nil {
					t.Errorf("without one: %v", err)
				}
			})
			if got := places(t, st); got != c.want {
				t.Errorf("the lines are %s, want %s", got, c.want)
			}
			if strings.Count(said, "\n") != 1 || !strings.Contains(said, c.kept+",") || !strings.Contains(said, c.now) {
				t.Errorf("it says %q", said)
			}
			if said := logged(t, func() { _ = keepVolumes(ctx, st, c.then) }); said != "" {
				t.Errorf("at the next start it says %q", said)
			}
		})
	}
}

// Two volumes that changed their places are put right together.
func TestL_C38_TwoVolumesThatChangedPlaces(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	for _, of := range []map[string]string{{"one": "/srv/1", "two": "/srv/2"}, {"one": "/srv/2", "two": "/srv/1"}} {
		if err := keepVolumes(ctx, st, volumes("/srv/a", of)); err != nil {
			t.Fatal(err)
		}
		if got, want := places(t, st), "media=/srv/a,one="+of["one"]+",two="+of["two"]; got != want {
			t.Errorf("%s, want %s", got, want)
		}
	}
}

// Every column of the records counts as a record's path, whichever names the file.
func TestL_C38_EveryRecordsPathHoldsItsVolume(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	tables, columns := 0, 0
	for table, of := range store.RecordPaths {
		tables++
		for _, column := range of {
			columns++
			// the table with this column alone, so that a row needs nothing else
			storetest.Exec(t, st, `DROP TABLE `+table+` CASCADE`)
			storetest.Exec(t, st, `CREATE TABLE `+table+` (`+column+` varchar)`)
			storetest.Exec(t, st, `INSERT INTO `+table+` VALUES ('/srv/a/x.mkv'), ('/srv/a'), ('/srv/ab'), (NULL)`)
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_volumes`)
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_volumes (name, place) VALUES ('media', '/srv/a')`)
			var moved *store.VolumeMoved
			if err := keepVolumes(ctx, st, volumes("/srv/b", nil)); !errors.As(err, &moved) || moved.Records != 2 {
				t.Errorf("%s.%s: %v", table, column, err)
			}
			storetest.Exec(t, st, `DELETE FROM `+table)
		}
	}
	if tables != 12 || columns != 17 {
		t.Errorf("%d columns of %d tables", columns, tables)
	}
}

// Of instances that start at once and mend a place each starts, and one says so.
func TestL_C38_InstancesThatMendAPlaceAtOnce(t *testing.T) {
	st := storetest.Open(t)
	if err := keepVolumes(context.Background(), st, volumes("/srv/a", map[string]string{"fast": "/srv/fsat"})); err != nil {
		t.Fatal(err)
	}
	right := volumes("/srv/a", map[string]string{"fast": "/srv/fast"})
	said := logged(t, func() {
		if err := errors.Join(startAtOnce(st, right, right, right, right)...); err != nil {
			t.Error(err)
		}
	})
	if got := places(t, st); got != "fast=/srv/fast,media=/srv/a" || strings.Count(said, "\n") != 1 {
		t.Errorf("%s, and they say %q", got, said)
	}
}

// aRole is the store as a role that may do what may says on the volumes' table,
// "" for nothing, and nothing else.
func aRole(t *testing.T, st *store.Store, may string) *store.Store {
	t.Helper()
	ctx := context.Background()
	role := fmt.Sprintf("names_%d_%d", os.Getpid(), time.Now().UnixNano())
	var schema string
	if err := st.Pool().QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `CREATE ROLE `+role)
	t.Cleanup(func() {
		storetest.Exec(t, st, `DROP OWNED BY `+role)
		storetest.Exec(t, st, `DROP ROLE `+role)
	})
	storetest.Exec(t, st, `GRANT USAGE ON SCHEMA `+schema+` TO `+role)
	if may != "" {
		storetest.Exec(t, st, `GRANT `+may+` ON com_nalet_katalog_volumes TO `+role)
	}
	as, err := store.New(ctx, st.Pool().Config().ConnString(), "", "", func(c *pgxpool.Config) {
		c.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, `SET ROLE `+role)
			return err
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(as.Close)
	return as
}

// A role that may not read or write the volumes' table, or a table that is gone,
// is said and stops no start. Any other error of the database ends it, and so does
// a place that is contradicted while nobody can tell what lies there.
func TestL_C38_AStartThatMayNotKeepThePlaces(t *testing.T) {
	ctx, cfg := context.Background(), volumes("/srv/a", nil)
	st := storetest.Open(t)
	for _, may := range []string{"", "SELECT"} {
		as := aRole(t, st, may)
		said := logged(t, func() {
			if err := keepVolumes(ctx, as, cfg); err != nil {
				t.Errorf("a role with %q: %v", may, err)
			}
		})
		if !strings.Contains(said, "can't be kept") || !strings.Contains(said, "42501") || strings.Count(said, "\n") != 1 {
			t.Errorf("a role with %q says %q", may, said)
		}
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_volumes (name, place) VALUES ('media', '/srv/elsewhere')`)
	if err := keepVolumes(ctx, aRole(t, st, "ALL"), cfg); err == nil || errors.Is(err, store.ErrVolumesUnkept) || !strings.Contains(err.Error(), "can't be told") {
		t.Errorf("a role that may not read the records: %v", err)
	}
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_volumes RENAME COLUMN place TO somewhere`)
	if err := keepVolumes(ctx, st, cfg); err == nil || errors.Is(err, store.ErrVolumesUnkept) {
		t.Errorf("another error of the database: %v", err)
	}
	storetest.Exec(t, st, `DROP TABLE com_nalet_katalog_volumes`)
	if _, err := st.KeepVolumes(ctx, map[string]string{"media": "/srv/a"}, true); !errors.Is(err, store.ErrVolumesUnkept) {
		t.Errorf("without the table: %v", err)
	}
}

// The service itself keeps the places at its start, and a refusal ends it.
func TestL_C38_TheRefusalEndsTheStart(t *testing.T) {
	st, dir := storetest.Open(t), t.TempDir()
	for k, v := range map[string]string{
		"DATABASE_URL": st.Pool().Config().ConnString(), "SPRING_DATASOURCE_URL": "", "DATABASE_USER": "", "DATABASE_PASSWORD": "",
		"SPRING_DATASOURCE_USERNAME": "", "SPRING_DATASOURCE_PASSWORD": "", "MEDIA_VOLUMES": "media=" + dir, "LIBRARY_VOLUMES": "",
		"SCANNER_NFS_ROOT": "", "NFS_ROOT": "", "PACKAGES_ROOT": "", "LIBRARY_ROOT": "", "WORK_ROOT": "", "ARRIVALS_ROOT": "", "EXTRAS_ROOT": "",
		"AUTH_DISABLED": "true", "OIDC_ISSUER": "", "KAFKA_BROKERS": "", "TMDB_API_KEY": "", "SERVER_PORT": "0",
	} {
		t.Setenv(k, v)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_volumes (name, place) VALUES ('media', '/srv/elsewhere')`)
	recorded(t, st, "/srv/elsewhere/x.mkv")
	ended := make(chan error, 1)
	go func() { ended <- run() }()
	select {
	case err := <-ended:
		var moved *store.VolumeMoved
		if !errors.As(err, &moved) || moved.Now != dir || moved.Records != 1 {
			t.Errorf("the start ends with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the service started")
	}
}

// notRecordPaths are the columns that look as if they held a full path and don't:
// what they hold.
var notRecordPaths = map[string]string{
	"com_nalet_katalog_beforefiles.filesorttitle":     "a sort title a file gave",
	"com_nalet_katalog_beforefiles.filetitle":         "a title a file gave",
	"com_nalet_katalog_collectionartwork.url":         "an address on the web",
	"com_nalet_katalog_collections.description":       "a text",
	"com_nalet_katalog_filelinks.file":                "a disk's own number of a file",
	"com_nalet_katalog_itemartwork.url":               "an address on the web",
	"com_nalet_katalog_itemdiagnostics.folderlisting": "a listing for people, which nothing opens",
	"com_nalet_katalog_itemdiagnostics.notes":         "a text for people",
	"com_nalet_katalog_itemsources.filename":          "a file's name alone",
	"com_nalet_katalog_itemsources.folder_id":         "an id",
	"com_nalet_katalog_itemsources.librarypath":       "the path in its library's folder",
	"com_nalet_katalog_itemtrailerlinks.url":          "an address on the web",
	"com_nalet_katalog_itemversions.failedfile":       "the path under the version's folder",
	"com_nalet_katalog_libraryfolders.path":           "the path on its volume, which has a column of its own",
	"com_nalet_katalog_matchanswers.files":            "what tells a title's files from others, of each path a digest",
	"com_nalet_katalog_personartwork.sourcepath":      "TMDB's path of a picture",
	"com_nalet_katalog_scanfiles.folder":              "a library's folder by its volume, archive:/films",
	"com_nalet_katalog_scanfiles.path":                "the path in that folder",
	"com_nalet_katalog_settings.valuetext":            "a setting",
	"com_nalet_katalog_storagemoves.file":             "the path in the title's folder, or a file's own name",
	"com_nalet_katalog_storagemoves.folders":          "a title's folders below the top of any storage, movies/3f/3f0c…",
	"com_nalet_katalog_volumes.place":                 "where a volume is, which this is about",
}

var likeAPath = regexp.MustCompile(`path|dir|folder|file|root|^place|location|listing`)

// Every column of the catalog's schema that is named like a path, or is as long as
// one, is one of store.RecordPaths, or on the list of those that hold something else.
func TestL_C38_EveryColumnThatMayHoldAPathIsKnown(t *testing.T) {
	st := storetest.Open(t)
	rows, err := st.Pool().Query(context.Background(), `SELECT table_name::text, column_name::text, data_type::text, COALESCE(character_maximum_length, 0)
		FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE table_schema = current_schema() AND t.table_type = 'BASE TABLE' AND data_type IN ('text', 'character varying', 'ARRAY', 'jsonb', 'json')
		ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	there := map[string]bool{}
	var table, column, kind string
	var length int
	if _, err := pgx.ForEachRow(rows, []any{&table, &column, &kind, &length}, func() error {
		at := table + "." + column
		there[at] = true
		if !likeAPath.MatchString(column) && (kind != "character varying" || length > 0 && length < 1024) {
			return nil
		}
		known, why := slices.Contains(store.RecordPaths[table], column), notRecordPaths[at]
		if known == (why != "") {
			t.Errorf("%s (%s %d): in store.RecordPaths %v, and on the list of what holds no path %q", at, kind, length, known, why)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for table, columns := range store.RecordPaths {
		for _, column := range columns {
			if !there[table+"."+column] {
				t.Errorf("the catalog has no %s.%s", table, column)
			}
		}
	}
	for at := range notRecordPaths {
		if !there[at] {
			t.Errorf("the catalog has no %s", at)
		}
	}
}

// What a title's way leaves in the catalog as a full path lies in those columns
// alone.
func TestL_C38_ATitlesPathsLieInTheKnownColumns(t *testing.T) {
	s := newSpeaker(t)
	s.goes()
	ctx := context.Background()
	rows, err := s.st.Pool().Query(ctx, `SELECT table_name::text, column_name::text FROM information_schema.columns c
		JOIN information_schema.tables t USING (table_schema, table_name)
		WHERE table_schema = current_schema() AND t.table_type = 'BASE TABLE' AND data_type IN ('text', 'character varying') ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (c [2]string, err error) { return c, row.Scan(&c[0], &c[1]) })
	if err != nil {
		t.Fatal(err)
	}
	met := 0
	for _, c := range all {
		column := pgx.Identifier{c[1]}.Sanitize() // a move's are from and to
		n := storetest.Count(t, s.st, `SELECT count(*) FROM `+c[0]+` WHERE `+column+` = $1::text OR starts_with(`+column+`, $1::text || '/')`, s.dir)
		if n == 0 {
			continue
		}
		if met++; !slices.Contains(store.RecordPaths[c[0]], c[1]) && notRecordPaths[c[0]+"."+c[1]] == "" {
			t.Errorf("%d rows of %s.%s hold a full path, and it is not of store.RecordPaths", n, c[0], c[1])
		}
	}
	if met < 10 {
		t.Errorf("%d columns with a path", met)
	}
}
