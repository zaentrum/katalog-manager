// Package storetest runs tests against a real PostgreSQL.
//
// A test that calls Open is skipped unless KATALOG_TEST_DATABASE_URL names a
// database in which it may create and drop schemas, for example
//
//	KATALOG_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable' go test ./...
//
// Each test gets a schema of its own, dropped when the test ends. It holds the
// base-schema tables this service reads and writes, lowercase as Postgres folded
// the CAP DDL, with every migration the service applies at startup, so the store
// meets the shape it meets in a deployment.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// EnvURL names the variable that points the tests at a database.
const EnvURL = "KATALOG_TEST_DATABASE_URL"

// EnvMountedAgain names the variable that says where the root of the disk with
// the temporary folders is mounted a second time (MountedTwice).
const EnvMountedAgain = "KATALOG_TEST_MOUNTED_AGAIN"

// MountedTwice is a second path of the folder dir, one that no link joins to
// it: its disk is mounted twice. macOS shows its data volume so; elsewhere
// EnvMountedAgain says where, as in CI, and then it has to be there. "" where
// nothing is mounted twice.
func MountedTwice(t testing.TB, dir string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	top, named := os.LookupEnv(EnvMountedAgain)
	if !named {
		top = "/System/Volumes/Data"
	}
	again := filepath.Join(top, real)
	a, err := os.Stat(real)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(again)
	if err == nil && os.SameFile(a, b) {
		return again
	}
	if named {
		t.Fatalf("%s=%s: %s is not %s there: %v", EnvMountedAgain, top, again, real, err)
	}
	return ""
}

// EnvNetworkShare names the variable that says where a folder is that another
// machine's network share is mounted at, and after a colon the folder on that
// machine, this one: "/srv/share:/srv/served", as in CI, where the tests may
// mount with sudo too.
const EnvNetworkShare = "KATALOG_TEST_NETWORK_SHARE"

// NetworkShare is a new folder of a network share, by its path on the server
// and by the path it is mounted at. It skips t where there is none.
func NetworkShare(t testing.TB) (served, mounted string) {
	t.Helper()
	at, on, ok := strings.Cut(os.Getenv(EnvNetworkShare), ":")
	if !ok {
		t.Skipf("%s names no network share", EnvNetworkShare)
	}
	served, err := os.MkdirTemp(on, "share")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(served) })
	mounted = filepath.Join(at, filepath.Base(served))
	if _, err := os.ReadDir(mounted); err != nil {
		t.Fatalf("the share does not show %s: %v", served, err)
	}
	return served, mounted
}

// Open returns a Store whose sessions work in a fresh schema, or skips t when
// no test database is configured.
func Open(t testing.TB) *store.Store {
	t.Helper()
	return OpenInTimeZone(t, "")
}

// OpenInTimeZone is Open asked for a session TimeZone of tz, e.g. a zone far
// from UTC to prove that a timestamp does not depend on it: the store works
// in UTC whatever it is asked. An empty tz asks for none.
func OpenInTimeZone(t testing.TB, tz string) *store.Store {
	t.Helper()
	st := openBeforeLibraries(t, tz)
	if err := st.EnsureLibraries(context.Background()); err != nil {
		t.Fatalf("apply the libraries migrations: %v", err)
	}
	if err := st.EnsureSourceFolders(context.Background()); err != nil {
		t.Fatalf("apply the source folders migration: %v", err)
	}
	if err := st.EnsureLibraryScans(context.Background()); err != nil {
		t.Fatalf("apply the library scans migration: %v", err)
	}
	if err := st.EnsureLibraryWatches(context.Background()); err != nil {
		t.Fatalf("apply the library watches migration: %v", err)
	}
	if err := st.EnsureCollections(context.Background()); err != nil {
		t.Fatalf("apply the collections migration: %v", err)
	}
	if err := st.EnsureFilmSeries(context.Background()); err != nil {
		t.Fatalf("apply the film series migration: %v", err)
	}
	if err := st.EnsureSidecarFiles(context.Background()); err != nil {
		t.Fatalf("apply the sidecar files migration: %v", err)
	}
	if err := st.EnsureHandedOver(context.Background()); err != nil {
		t.Fatalf("apply the handed over identity migration: %v", err)
	}
	if err := st.EnsureTitleFields(context.Background()); err != nil {
		t.Fatalf("apply the title fields migration: %v", err)
	}
	if err := st.EnsureRemovedExtras(context.Background()); err != nil {
		t.Fatalf("apply the removed extras migration: %v", err)
	}
	if err := st.EnsureExportTickets(context.Background()); err != nil {
		t.Fatalf("apply the export tickets migration: %v", err)
	}
	if err := st.EnsureStorages(context.Background()); err != nil {
		t.Fatalf("apply the storages migration: %v", err)
	}
	if err := st.EnsureCommandKeys(context.Background()); err != nil {
		t.Fatalf("apply the command keys migration: %v", err)
	}
	if err := st.EnsureHoldOwners(context.Background()); err != nil {
		t.Fatalf("apply the hold owners migration: %v", err)
	}
	if err := st.EnsureVolumes(context.Background()); err != nil {
		t.Fatalf("apply the volumes migration: %v", err)
	}
	if err := st.EnsureEpisodeLists(context.Background()); err != nil {
		t.Fatalf("apply the episode lists migration: %v", err)
	}
	if err := st.EnsureStorageMoves(context.Background()); err != nil {
		t.Fatalf("apply the storage moves migration: %v", err)
	}
	if err := st.EnsureFinishedTo(context.Background()); err != nil {
		t.Fatalf("apply the finished titles migration: %v", err)
	}
	if err := st.EnsureMatchChecks(context.Background()); err != nil {
		t.Fatalf("apply the match checks migration: %v", err)
	}
	if err := st.EnsureMatchWhole(context.Background()); err != nil {
		t.Fatalf("apply the whole match migration: %v", err)
	}
	if err := st.EnsureDescribed(context.Background()); err != nil {
		t.Fatalf("apply the described titles migration: %v", err)
	}
	if err := st.EnsureMatchAnswers(context.Background()); err != nil {
		t.Fatalf("apply the match answers migration: %v", err)
	}
	if err := st.EnsureWrongCounts(context.Background()); err != nil {
		t.Fatalf("apply the wrong counts migration: %v", err)
	}
	return st
}

// OpenBeforeLibraries is Open without migrations 061 and 062: a catalog as
// the service of before them leaves it, whose titles have no library.
func OpenBeforeLibraries(t testing.TB) *store.Store {
	t.Helper()
	return openBeforeLibraries(t, "")
}

func openBeforeLibraries(t testing.TB, tz string) *store.Store {
	t.Helper()
	st := open(t, tz)
	ctx := context.Background()
	if err := st.EnsureRemovedMarks(ctx); err != nil {
		t.Fatalf("apply the removed marks migration: %v", err)
	}
	if err := st.EnsureDeletionLog(ctx); err != nil {
		t.Fatalf("apply the deletion log migration: %v", err)
	}
	if err := st.EnsurePeople(ctx); err != nil {
		t.Fatalf("apply the people migration: %v", err)
	}
	if err := st.EnsureItemLockedFields(ctx); err != nil {
		t.Fatalf("apply the item locked fields migration: %v", err)
	}
	if err := st.EnsureCreditDetails(ctx); err != nil {
		t.Fatalf("apply the credit details migration: %v", err)
	}
	if err := st.EnsureStepRetries(ctx); err != nil {
		t.Fatalf("apply the step retries migration: %v", err)
	}
	if err := st.EnsureFileLinks(ctx); err != nil {
		t.Fatalf("apply the file links migration: %v", err)
	}
	if err := st.EnsureScanJobRunner(ctx); err != nil {
		t.Fatalf("apply the scan job runner migration: %v", err)
	}
	if err := st.EnsureItemRatings(ctx); err != nil {
		t.Fatalf("apply the item ratings migration: %v", err)
	}
	if err := st.EnsureTrackLanguages(ctx); err != nil {
		t.Fatalf("apply the track languages migration: %v", err)
	}
	if err := st.EnsureSubtitleForced(ctx); err != nil {
		t.Fatalf("apply the subtitle forced migration: %v", err)
	}
	if err := st.EnsureItemExtras(ctx); err != nil {
		t.Fatalf("apply the item extras migration: %v", err)
	}
	if err := st.EnsureLibrary(ctx); err != nil {
		t.Fatalf("apply the library migrations: %v", err)
	}
	if err := st.EnsureReencodeQueue(ctx); err != nil {
		t.Fatalf("apply the re-encode queue migration: %v", err)
	}
	if err := st.EnsureTakeIn(ctx); err != nil {
		t.Fatalf("apply the take-in migration: %v", err)
	}
	if err := st.EnsureMultiEpisodeFiles(ctx); err != nil {
		t.Fatalf("apply the multi-episode files migration: %v", err)
	}
	if err := st.EnsureSeriesScanTitle(ctx); err != nil {
		t.Fatalf("apply the series scan title migration: %v", err)
	}
	if err := st.EnsureIdentityIndexes(ctx); err != nil {
		t.Fatalf("apply the identity indexes migration: %v", err)
	}
	if err := st.EnsureAttachedSubtitles(ctx); err != nil {
		t.Fatalf("apply the attached subtitles migration: %v", err)
	}
	if err := st.EnsureLibraryWriteThrough(ctx); err != nil {
		t.Fatalf("apply the library write-through migration: %v", err)
	}
	if err := st.EnsureCompliance(ctx); err != nil {
		t.Fatalf("apply the library compliance migration: %v", err)
	}
	if err := st.EnsureRetireRuns(ctx); err != nil {
		t.Fatalf("apply the retire runs migration: %v", err)
	}
	if err := st.EnsureStyledSubtitles(ctx); err != nil {
		t.Fatalf("apply the styled subtitles migration: %v", err)
	}
	if err := st.EnsurePictureAreas(ctx); err != nil {
		t.Fatalf("apply the picture areas migration: %v", err)
	}
	if err := st.EnsureChapterReads(ctx); err != nil {
		t.Fatalf("apply the chapter reads migration: %v", err)
	}
	if err := st.EnsureSupersededSources(ctx); err != nil {
		t.Fatalf("apply the superseded sources migration: %v", err)
	}
	if err := st.EnsureSupersededDecisions(ctx); err != nil {
		t.Fatalf("apply the superseded decisions migration: %v", err)
	}
	if err := st.EnsureSupersededHoldCheck(ctx); err != nil {
		t.Fatalf("apply the superseded hold check migration: %v", err)
	}
	if err := st.EnsureHeldPackages(ctx); err != nil {
		t.Fatalf("apply the held packages migration: %v", err)
	}
	if err := st.EnsureSourceCaptions(ctx); err != nil {
		t.Fatalf("apply the source captions migration: %v", err)
	}
	if err := st.EnsureCaptionsWaiting(ctx); err != nil {
		t.Fatalf("apply the captions waiting migration: %v", err)
	}
	if err := st.EnsureCaptionsSpan(ctx); err != nil {
		t.Fatalf("apply the captions span migration: %v", err)
	}
	if err := st.EnsureCaptionScans(ctx); err != nil {
		t.Fatalf("apply the caption scans migration: %v", err)
	}
	if err := st.EnsureOriginalLanguage(ctx); err != nil {
		t.Fatalf("apply the original language migration: %v", err)
	}
	if err := st.EnsureStepFacts(ctx); err != nil {
		t.Fatalf("apply the step facts migration: %v", err)
	}
	if err := st.EnsureOtherFacts(ctx); err != nil {
		t.Fatalf("apply the other facts migration: %v", err)
	}
	if err := st.EnsureFailedChecks(ctx); err != nil {
		t.Fatalf("apply the failed checks migration: %v", err)
	}
	return st
}

// OpenBase is Open without the migrations the service applies at startup: the
// base tables as a catalog older than them has them, for a test that applies
// a migration itself or proves something works without it.
func OpenBase(t testing.TB) *store.Store {
	t.Helper()
	return open(t, "")
}

func open(t testing.TB, tz string) *store.Store {
	t.Helper()
	dsn := os.Getenv(EnvURL)
	if dsn == "" {
		t.Skipf("set %s to run the tests that need PostgreSQL", EnvURL)
	}
	ctx := context.Background()
	schema := "katalog_test_" + randomHex(t, 6)

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to %s: %v", EnvURL, err)
	}
	defer admin.Close(ctx)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		ctx := context.Background()
		c, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
			return
		}
		defer c.Close(ctx)
		if _, err := c.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})

	params := map[string]string{"search_path": schema}
	if tz != "" {
		params["timezone"] = tz
	}
	// the service is held to its rule of one connection at a time (nesting.go)
	n := watched(t)
	st, err := store.New(ctx, withSession(dsn, params), "", "", n.Watch)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)                          // runs before the schema is dropped
	t.Cleanup(func() { dblock.Wait(st.Pool()) }) // and this before it, as run does

	if _, err := st.Pool().Exec(ctx, baseSchema); err != nil {
		t.Fatalf("create the base tables: %v", err)
	}
	// A test scans the files it wrote a moment ago, which a scan passes over as
	// still changing by default. One of that rule sets it itself.
	if _, err := st.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('settle', 'scan.settle', '0')`); err != nil {
		t.Fatalf("set scan.settle: %v", err)
	}
	return st
}

// Exec runs one statement in the test's schema and fails t on error.
func Exec(t testing.TB, st *store.Store, sql string, args ...any) {
	t.Helper()
	if _, err := st.Pool().Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", firstLine(sql), err)
	}
}

// Count returns the one number a query selects, e.g. a count(*).
func Count(t testing.TB, st *store.Store, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := st.Pool().QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", firstLine(sql), err)
	}
	return n
}

// Deadlocks has the next n changes of items given up as a deadlock, as the
// database gives up the one of two writers that wait for each other. The
// sequence deadlocks counts the changes tried.
func Deadlocks(t testing.TB, st *store.Store, n int) {
	t.Helper()
	Exec(t, st, `CREATE SEQUENCE deadlocks`)
	Exec(t, st, `CREATE FUNCTION deadlock() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF nextval('deadlocks') <= TG_ARGV[0]::int THEN
			RAISE EXCEPTION 'deadlock detected' USING ERRCODE = 'deadlock_detected';
		END IF;
		RETURN NULL;
	END $$`)
	Exec(t, st, fmt.Sprintf(`CREATE TRIGGER deadlock BEFORE UPDATE OR DELETE ON com_nalet_katalog_items
		FOR EACH STATEMENT EXECUTE FUNCTION deadlock(%d)`, n))
}

// SlowAsset has whoever writes the asset of the file at path wait 1.5 seconds
// with it, longer than the database takes to look for a deadlock, before it
// writes on.
func SlowAsset(t testing.TB, st *store.Store, path string) {
	t.Helper()
	Exec(t, st, `CREATE FUNCTION slow() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.path = TG_ARGV[0] AND (TG_OP = 'INSERT' OR OLD.path IS DISTINCT FROM NEW.path) THEN
			PERFORM pg_sleep(1.5);
		END IF;
		RETURN NULL;
	END $$`)
	Exec(t, st, `CREATE TRIGGER slow AFTER INSERT OR UPDATE ON com_nalet_katalog_playbackassets
		FOR EACH ROW EXECUTE FUNCTION slow('`+strings.ReplaceAll(path, "'", "''")+`')`)
}

// Writing is until another session has written to the test catalog's assets and
// has not ended.
func Writing(t testing.TB, st *store.Store) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if Count(t, st, `SELECT count(*) FROM pg_locks WHERE granted AND mode = 'RowExclusiveLock'
			AND relation = to_regclass('com_nalet_katalog_playbackassets')`) > 0 {
			return
		}
	}
	t.Fatal("no one wrote an asset")
}

// Paused has whoever writes a row of table wait with it, written and not
// committed, until release is called; written is until someone does.
func Paused(t testing.TB, st *store.Store, table string) (written, release func()) {
	t.Helper()
	const gate = `hashtext('paused/' || current_schema())`
	Exec(t, st, `CREATE FUNCTION paused() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		PERFORM pg_advisory_xact_lock_shared(`+gate+`);
		RETURN NULL;
	END $$`)
	Exec(t, st, `CREATE TRIGGER paused AFTER INSERT OR UPDATE ON `+table+` FOR EACH ROW EXECUTE FUNCTION paused()`)
	tx, err := st.Pool().Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	release = func() { _ = tx.Rollback(context.Background()) }
	t.Cleanup(release)
	if _, err := tx.Exec(context.Background(), `SELECT pg_advisory_xact_lock(`+gate+`)`); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			if Count(t, st, `SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
				AND objid::bigint = `+gate+`::bigint & 4294967295`) > 0 {
				return
			}
		}
		t.Fatalf("no one wrote a row of %s", table)
	}, release
}

// Waiting is until a session waits for a table of the test catalog's.
func Waiting(t testing.TB, st *store.Store) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if Count(t, st, `SELECT count(*) FROM pg_locks WHERE NOT granted AND relation IN (
			to_regclass('com_nalet_katalog_playbackassets'), to_regclass('com_nalet_katalog_itemsources'),
			to_regclass('com_nalet_katalog_itemextras'))`) > 0 {
			return
		}
	}
	t.Fatal("no one waited for a table")
}

// AddItem inserts an item; parentID may be empty.
func AddItem(t testing.TB, st *store.Store, id, typ, title, parentID string) {
	t.Helper()
	var parent *string
	if parentID != "" {
		parent = &parentID
	}
	Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, parent_id, createdat, modifiedat)
		VALUES ($1, $2, $3, $4, now(), now())`, id, typ, title, parent)
}

// facets are the tables whose rows hang off an item and go with it, each with
// a statement that gives an item ($1) one row there.
var facets = []struct{ table, insert string }{
	{"com_nalet_katalog_itemgenres", `(id, item_id, genre_id) VALUES (gen_random_uuid()::varchar, $1, 'g')`},
	{"com_nalet_katalog_itempeople", `(id, item_id, person_id, role) VALUES (gen_random_uuid()::varchar, $1, 'p', 'actor')`},
	{"com_nalet_katalog_itemtags", `(id, item_id, tag) VALUES (gen_random_uuid()::varchar, $1, 'tag')`},
	{"com_nalet_katalog_itemexternalids", `(id, item_id, source, externalid) VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '1')`},
	{"com_nalet_katalog_itemartwork", `(id, item_id, kind, url) VALUES (gen_random_uuid()::varchar, $1, 'poster', 'u')`},
	{"com_nalet_katalog_itemartworkdata", `(id, item_id, kind, contenttype) VALUES (gen_random_uuid()::varchar, $1, 'poster', 'image/png')`},
	{"com_nalet_katalog_playbackassets", `(id, item_id, path) VALUES (gen_random_uuid()::varchar, $1::varchar, '/media/' || $1::varchar)`},
	{"com_nalet_katalog_subtitleassets", `(id, item_id, path) VALUES (gen_random_uuid()::varchar, $1::varchar, '/media/' || $1::varchar || '.srt')`},
	{"com_nalet_katalog_mediasegments", `(id, item_id, kind, startms, endms, source) VALUES (gen_random_uuid()::varchar, $1, 'intro', 0, 1, 'manual')`},
	{"com_nalet_katalog_removedmarks", `(item_id, kind) VALUES ($1, 'preview')`},
	{"com_nalet_katalog_itemchapters", `(id, item_id, startms, endms) VALUES (gen_random_uuid()::varchar, $1, 0, 1)`},
	{"com_nalet_katalog_itemtrailerlinks", `(id, item_id, source, url) VALUES (gen_random_uuid()::varchar, $1, 'tmdb', 'u')`},
	{"com_nalet_katalog_itemdiagnostics", `(id, item_id) VALUES (gen_random_uuid()::varchar, $1)`},
	{"com_nalet_katalog_itemprocessingsteps", `(id, item_id, step) VALUES (gen_random_uuid()::varchar, $1, 'scan')`},
	{"com_nalet_katalog_itemtracks", `(item_id, kind, ordinal, language) VALUES ($1, 'audio', 0, 'und')`},
	{"com_nalet_katalog_itemtracklanguages", `(item_id, kind, ordinal, language) VALUES ($1, 'audio', 0, 'zxx')`},
	{"com_nalet_katalog_itemextras", `(id, item_id, kind, title, registeredby) VALUES (gen_random_uuid()::varchar, $1, 'trailer', 'Trailer', 'api')`},
	{"com_nalet_katalog_itemsources", `(id, item_id, filename, sizebytes) VALUES (gen_random_uuid()::varchar, $1, 'a.mkv', 1)`},
	{"com_nalet_katalog_itemversions", `(id, item_id, state) VALUES (gen_random_uuid()::varchar, $1, 'superseded')`},
	{"com_nalet_katalog_fontassets", `(id, item_id, path, ordinal) VALUES (gen_random_uuid()::varchar, $1::varchar, '/library/' || $1::varchar || '/subs/fonts/0.ttf', 0)`},
	{"com_nalet_katalog_pictureareas", `(id, kind, item_id) VALUES (gen_random_uuid()::varchar, 'extra', $1)`},
}

// AddFacets gives an item one row in every table that hangs off it.
func AddFacets(t testing.TB, st *store.Store, itemID string) {
	t.Helper()
	for _, f := range facets {
		Exec(t, st, `INSERT INTO `+f.table+` `+f.insert, itemID)
	}
}

// FacetRows counts the rows that hang off an item, across those tables.
func FacetRows(t testing.TB, st *store.Store, itemID string) int {
	t.Helper()
	n := 0
	for _, f := range facets {
		n += Count(t, st, `SELECT count(*) FROM `+f.table+` WHERE item_id = $1`, itemID)
	}
	return n
}

// Facets is how many rows AddFacets gives an item.
var Facets = len(facets)

// Deleted reads the deletion log's row for id; ok is false when there is none.
func Deleted(t testing.TB, st *store.Store, id string) (d model.DeletedItem, ok bool) {
	t.Helper()
	err := st.Pool().QueryRow(context.Background(), `SELECT id, type, title, deletedat, deletedby, reason
		FROM com_nalet_katalog_deleteditems WHERE id = $1`, id).
		Scan(&d.ID, &d.Type, &d.Title, &d.DeletedAt, &d.DeletedBy, &d.Reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return d, false
	}
	if err != nil {
		t.Fatalf("read the deletion log row of %s: %v", id, err)
	}
	return d, true
}

// withSession adds session settings to dsn. pgx passes parameters it does not
// know on to the server, which applies them to every session it opens.
func withSession(dsn string, params map[string]string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		if u, err := url.Parse(dsn); err == nil {
			q := u.Query()
			for k, v := range params {
				q.Set(k, v)
			}
			u.RawQuery = q.Encode()
			return u.String()
		}
	}
	for k, v := range params {
		dsn += " " + k + "=" + v
	}
	return dsn
}

func randomHex(t testing.TB, n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i] + " …"
	}
	return s
}

// baseSchema is the part of the CAP base schema this service touches, column for
// column as the cds-generated DDL declares it (lowercase, as Postgres folded it),
// plus the processing-step upsert key a later migration added.
const baseSchema = `
CREATE TABLE com_nalet_katalog_items (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  createdat TIMESTAMP, createdby VARCHAR(255), modifiedat TIMESTAMP, modifiedby VARCHAR(255),
  type VARCHAR(20) NOT NULL,
  title VARCHAR(255) NOT NULL,
  sorttitle VARCHAR(255), year INTEGER, description TEXT, rating DECIMAL(3, 1), durationms BIGINT,
  parent_id VARCHAR(36), seasonnumber INTEGER, episodenumber INTEGER, tagline VARCHAR(500),
  metadatalocked BOOLEAN NOT NULL DEFAULT false
);
CREATE TABLE com_nalet_katalog_itemexternalids (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  source VARCHAR(30) NOT NULL, externalid VARCHAR(120) NOT NULL
);
CREATE TABLE com_nalet_katalog_itemartwork (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  kind VARCHAR(20) NOT NULL, url VARCHAR(2048) NOT NULL
);
CREATE TABLE com_nalet_katalog_itemartworkdata (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  kind VARCHAR(20) NOT NULL, contenttype VARCHAR(80) NOT NULL, bytes BYTEA, fetchedat TIMESTAMP
);
CREATE TABLE com_nalet_katalog_playbackassets (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  path VARCHAR(2048) NOT NULL, codec VARCHAR(40), resolution VARCHAR(40), bitratekbps INTEGER,
  sizebytes BIGINT, hash VARCHAR(160), isprimary BOOLEAN DEFAULT FALSE, kind VARCHAR(20) DEFAULT 'primary',
  audiocodec VARCHAR(40), audiolanguage VARCHAR(10), audiochannels INTEGER, audiobitratekbps INTEGER,
  audiotrackcount INTEGER, subtitletrackcount INTEGER, durationms BIGINT
);
CREATE TABLE com_nalet_katalog_subtitleassets (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  path VARCHAR(2048) NOT NULL, format VARCHAR(10), lang VARCHAR(10), label VARCHAR(120),
  isdefault BOOLEAN DEFAULT FALSE
);
CREATE TABLE com_nalet_katalog_mediasegments (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  createdat TIMESTAMP, createdby VARCHAR(255), modifiedat TIMESTAMP, modifiedby VARCHAR(255),
  item_id VARCHAR(36) NOT NULL, kind VARCHAR(20) NOT NULL, startms BIGINT NOT NULL, endms BIGINT NOT NULL,
  source VARCHAR(30) NOT NULL, confidence DECIMAL(3, 2), label VARCHAR(120)
);
CREATE TABLE com_nalet_katalog_itemtrailerlinks (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  createdat TIMESTAMP, createdby VARCHAR(255), modifiedat TIMESTAMP, modifiedby VARCHAR(255),
  item_id VARCHAR(36) NOT NULL, source VARCHAR(20) NOT NULL, site VARCHAR(40), externalid VARCHAR(120),
  url VARCHAR(2048) NOT NULL, title VARCHAR(255), durationsec INTEGER, publishedat TIMESTAMP,
  downloadedat TIMESTAMP, localpath VARCHAR(2048)
);
CREATE TABLE com_nalet_katalog_itemdiagnostics (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  generatedat TIMESTAMP, sourcepath VARCHAR(2048), sourcesize BIGINT, sourcemtime TIMESTAMP,
  ffprobedata TEXT, folderlisting TEXT, notes VARCHAR(1024)
);
CREATE TABLE com_nalet_katalog_itemprocessingsteps (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  createdat TIMESTAMP, createdby VARCHAR(255), modifiedat TIMESTAMP, modifiedby VARCHAR(255),
  item_id VARCHAR(36) NOT NULL, step VARCHAR(20) NOT NULL, status VARCHAR(20) NOT NULL DEFAULT 'pending',
  startedat TIMESTAMP, finishedat TIMESTAMP, attempts INTEGER DEFAULT 0, error VARCHAR(500), details TEXT
);
CREATE UNIQUE INDEX idx_processingsteps_item_step ON com_nalet_katalog_itemprocessingsteps (item_id, step);
CREATE TABLE com_nalet_katalog_genres (
  id VARCHAR(36) NOT NULL PRIMARY KEY, name VARCHAR(80) NOT NULL
);
CREATE TABLE com_nalet_katalog_itemgenres (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL, genre_id VARCHAR(36) NOT NULL
);
CREATE TABLE com_nalet_katalog_people (
  id VARCHAR(36) NOT NULL PRIMARY KEY, name VARCHAR(255) NOT NULL
);
CREATE TABLE com_nalet_katalog_itempeople (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL,
  person_id VARCHAR(36) NOT NULL, role VARCHAR(40) NOT NULL
);
CREATE TABLE com_nalet_katalog_itemtags (
  id VARCHAR(36) NOT NULL PRIMARY KEY, item_id VARCHAR(36) NOT NULL, tag VARCHAR(120) NOT NULL
);
CREATE TABLE com_nalet_katalog_itemchapters (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  createdat TIMESTAMP, createdby VARCHAR(255), modifiedat TIMESTAMP, modifiedby VARCHAR(255),
  item_id VARCHAR(36) NOT NULL, startms BIGINT NOT NULL, endms BIGINT NOT NULL, title VARCHAR(120),
  ordinal INTEGER
);
CREATE TABLE com_nalet_katalog_settings (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  createdat TIMESTAMP, createdby VARCHAR(255), modifiedat TIMESTAMP, modifiedby VARCHAR(255),
  key VARCHAR(120) NOT NULL, valuetext VARCHAR(2000) NOT NULL DEFAULT '',
  valuetype VARCHAR(20) NOT NULL DEFAULT 'string', description TEXT
);
CREATE TABLE com_nalet_katalog_scanjobs (
  id VARCHAR(36) NOT NULL PRIMARY KEY, source VARCHAR(20) NOT NULL,
  status VARCHAR(20) NOT NULL DEFAULT 'queued', startedat TIMESTAMP, finishedat TIMESTAMP,
  errormessage TEXT, filesseen INTEGER DEFAULT 0, itemsinserted INTEGER DEFAULT 0, itemsupdated INTEGER DEFAULT 0
);
CREATE TABLE com_nalet_katalog_enrichmentstatuscodes (
  code VARCHAR(20) NOT NULL PRIMARY KEY, name VARCHAR(40)
);
`
