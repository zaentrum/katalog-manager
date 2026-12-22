package store_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C6 of the specification: migration 066, the scans and their files.

// Migration 066 applies to a catalog with scans and titles, twice, and leaves
// every row as it is; a scan from before it runs beside those of the libraries.
// It is put off on a catalog without the libraries, and mended when a part of it
// is missing.
func TestLC6TheMigrationApplies(t *testing.T) {
	ctx := context.Background()
	st := storetest.OpenBeforeLibraries(t)
	if err := st.EnsureLibraryScans(ctx); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.LibraryScansReady(ctx); ok || err != nil {
		t.Fatalf("without the libraries it is applied: %v %v", ok, err)
	}
	if err := st.EnsureLibraries(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary) VALUES
		('a1', 'm1', '/media/' || repeat('long ', 380), 5, true)`)
	for _, id := range []string{"old1", "old2"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat) VALUES ($1, 'nfs', 'running', localtimestamp)`, id)
	}
	written := func() string {
		var s string
		if err := st.Pool().QueryRow(ctx, `SELECT (SELECT string_agg(xmin::text, ' ' ORDER BY id) FROM com_nalet_katalog_items) || ' ' ||
			(SELECT string_agg(xmin::text, ' ' ORDER BY id) FROM com_nalet_katalog_playbackassets) || ' ' ||
			(SELECT string_agg(xmin::text, ' ' ORDER BY id) FROM com_nalet_katalog_scanjobs)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := written()
	if err := st.EnsureLibraryScans(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, migrations.LibraryScans)
	if after := written(); after != before {
		t.Errorf("the migration wrote rows: %s, before %s", after, before)
	}
	for _, id := range []string{"films", "kids", ""} {
		if _, started, err := st.StartLibraryScan(ctx, id, model.ScanByService, "h/1"); err != nil || !started {
			t.Errorf("a scan of %q beside those from before: %v %v", id, started, err)
		}
	}
	if old, err := st.GetScanJob(ctx, "old1"); err != nil || old.Added != nil || old.Scope != nil || old.LibraryID != nil {
		t.Errorf("a scan from before: %+v, %v", old, err)
	}
	for _, part := range []string{`DROP INDEX idx_scanjobs_running`, `DROP INDEX idx_playbackassets_path`, `DROP TABLE com_nalet_katalog_scanfiles`,
		`DROP TRIGGER file_replaced ON com_nalet_katalog_playbackassets`, `DROP TRIGGER file_given ON com_nalet_katalog_playbackassets`, `ALTER TABLE com_nalet_katalog_playbackassets DROP COLUMN missingsince`} {
		storetest.Exec(t, st, part)
		if err := st.EnsureLibraryScans(ctx); err != nil {
			t.Fatal(err)
		}
		if ok, err := st.LibraryScansReady(ctx); !ok || err != nil {
			t.Errorf("after %s it is not mended: %v", part, err)
		}
		if n := storetest.Count(t, st, `SELECT (to_regclass('idx_scanjobs_running') IS NOT NULL)::int + (to_regclass('idx_playbackassets_path') IS NOT NULL)::int
			+ (to_regclass('com_nalet_katalog_scanfiles') IS NOT NULL)::int + (SELECT count(*) FROM pg_trigger WHERE tgname IN ('file_replaced', 'file_given')
				AND tgrelid = 'com_nalet_katalog_playbackassets'::regclass)::int + (SELECT count(*) FROM pg_attribute WHERE attname = 'missingsince'
				AND attrelid = 'com_nalet_katalog_playbackassets'::regclass)::int`); n != 6 {
			t.Errorf("after %s %d of 6 parts are there", part, n)
		}
	}
}

// The migration waits for a table others read a few seconds at a time.
func TestLC6TheMigrationGivesWayToReaders(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_playbackassets DROP COLUMN missingsince`)
	tx, err := st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT count(*) FROM com_nalet_katalog_playbackassets`); err != nil {
		t.Fatal(err)
	}
	restore := store.SetStyledLockWaits("100ms", 2, 10*time.Millisecond)
	defer restore()
	if err := st.EnsureLibraryScans(ctx); err == nil {
		t.Error("the migration was applied while the table was read throughout")
	}
	_ = tx.Rollback(ctx)
	if err := st.EnsureLibraryScans(ctx); err != nil {
		t.Errorf("once the table was let go: %v", err)
	}
}

// A row that is given another file loses what the scans kept of the one before,
// whoever writes it, and at the same path too; a change of the size alone leaves
// it gone.
func TestLC6WhatIsKeptOfAFileGoesWithIt(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary) VALUES ('a', 'm1', '/a', 5, true)`)
	for _, c := range []struct{ set, want string }{
		{`codec = 'hevc', sizebytes = 5`, "time gone"},
		{`path = '/a', sizebytes = 5`, " "},
		{`path = '/a', sizebytes = 6`, " "},
		{`sizebytes = 6`, " gone"},
		{`path = '/b'`, " "},
		{`path = '/b', sizebytes = 7, filemodifiedat = now() - interval '1 hour'`, "time "},
	} {
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET path = '/a', sizebytes = 5`)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET filemodifiedat = now(), missingsince = now()`)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET `+c.set)
		var got string
		if err := st.Pool().QueryRow(context.Background(), `SELECT CASE WHEN filemodifiedat IS NULL THEN '' ELSE 'time' END || ' ' ||
			CASE WHEN missingsince IS NULL THEN '' ELSE 'gone' END FROM com_nalet_katalog_playbackassets`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("SET %s keeps %q, want %q", c.set, got, c.want)
		}
	}
}

// Scans of more than 90 days ago go, with their files, a few rows at a time,
// but for the last 20 of each library that is there and one that runs.
func TestLC6OldScansGo(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind, deletedat) VALUES ('films', 'Films', 'movies', NULL),
		('kids', 'Kids', 'shows', NULL), ('gone', 'Gone', 'movies', now())`)
	// films: 30 of 100 days ago and 5 of 10; kids: 25 of 89 days ago; gone: 3 of
	// 100; and one of films that runs since 200 days.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat, library_id, scope)
		SELECT l || lpad(n::text, 3, '0'), 'nfs', 'done', localtimestamp - make_interval(days => d, mins => n), localtimestamp - make_interval(days => d), l, 'full'
		FROM (VALUES ('films', 30, 100), ('filmsnew', 5, 10), ('kids', 25, 89), ('gone', 3, 100)) v(l, c, d), generate_series(1, c) n`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_scanjobs SET library_id = 'films' WHERE library_id = 'filmsnew'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, library_id, scope)
		VALUES ('runs', 'nfs', 'running', localtimestamp - interval '200 days', 'films', 'full')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanfiles (scanjob_id, n, path, outcome, kind)
		SELECT id, n, 'f' || n, 'added', 'added' FROM com_nalet_katalog_scanjobs, generate_series(1, 100) n`)
	storetest.Exec(t, st, `CREATE TABLE steps (n int)`)
	storetest.Exec(t, st, `CREATE FUNCTION step() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN INSERT INTO steps SELECT count(*) FROM old; RETURN NULL; END $$`)
	storetest.Exec(t, st, `CREATE TRIGGER step AFTER DELETE ON com_nalet_katalog_scanfiles REFERENCING OLD TABLE AS old FOR EACH STATEMENT EXECUTE FUNCTION step()`)
	n, err := st.DropOldScans(ctx, 70, 0)
	if err != nil || n != 18 {
		t.Errorf("%d scans went, %v; want 15 of films and 3 of the deleted library", n, err)
	}
	for id, want := range map[string]int{"films": 21, "kids": 25, "gone": 0} {
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE library_id = $1`, id); n != want {
			t.Errorf("%d of %s are kept, want %d", n, id, want)
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanfiles`); n != 4600 {
		t.Errorf("%d files are kept, want those of 46 scans", n)
	}
	if n := storetest.Count(t, st, `SELECT max(n) FROM steps`); n != 70 {
		t.Errorf("%d files went in one step, want 70 at most", n)
	}
	if n, err := st.DropOldScans(ctx, 70, 0); err != nil || n != 0 {
		t.Errorf("again: %d, %v", n, err)
	}
}

// A file of a scan is its path, after the folder for one of an added folder,
// with one slash between them also where the folder is a volume's root.
func TestTheFileOfAScansEntry_K_C32(t *testing.T) {
	for want, f := range map[string]store.ScanFile{
		"a.mkv":                {Path: "a.mkv"},
		"films/a.mkv":          {Path: "films/a.mkv"},
		"archive:/films/a.mkv": {Folder: "archive:/films", Path: "a.mkv"},
		"archive:/a.mkv":       {Folder: "archive:/", Path: "a.mkv"},
	} {
		if got := f.File(); got != want {
			t.Errorf("the file of %q in %q: %q, want %q", f.Path, f.Folder, got, want)
		}
	}
}

// Of the scans from before migration 066 the last 20 are kept too, however many
// of no library came since: they tell an install that was there before.
func TestLC7TheScansFromBeforeAreKept(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat, scope)
		SELECT scope || d || '-' || n, 'nfs', 'done', localtimestamp - make_interval(days => d, mins => n), localtimestamp - make_interval(days => d), NULLIF(scope, 'before')
		FROM (VALUES ('before', 200), ('full', 100)) v(scope, d), generate_series(1, 22) n`)
	if n, err := st.DropOldScans(context.Background(), 70, 0); err != nil || n != 4 {
		t.Errorf("%d scans went, %v; want 2 of each", n, err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE scope IS NULL`); n != 20 {
		t.Errorf("%d scans from before are kept, want 20", n)
	}
}

// Every page of the scans, in each order and both ways, one after the other,
// holds each scan once, in its order.
func TestLC6ThePagesOfTheScans(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat, library_id, scope, trigger, added, changed, gone, passedover)
		SELECT 's' || lpad(n::text, 3, '0'), 'nfs', CASE n % 7 WHEN 0 THEN 'failed' ELSE 'done' END, localtimestamp - make_interval(mins => n / 3),
			localtimestamp - make_interval(mins => n / 3) + make_interval(secs => n % 5), CASE n % 2 WHEN 0 THEN 'films' ELSE 'kids' END, 'full',
			(ARRAY['admin', 'folder', 'schedule', 'nightly', 'watch', 'startup', 'service'])[1 + n % 7],
			CASE n % 4 WHEN 0 THEN 3 ELSE 0 END, 0, 0, 0
		FROM generate_series(1, 41) n`)
	for _, sort := range []string{"", "when", "added", "changed", "gone", "passed", "took"} {
		for _, down := range []bool{false, true} {
			f := store.ScanFilter{Sort: sort, Descending: down, First: 7}
			seen := map[string]bool{}
			for {
				page, total, next, err := st.Scans(ctx, f)
				if err != nil || total != 41 || len(page) > 7 {
					t.Fatalf("by %q: %d of %d, %v", sort, len(page), total, err)
				}
				for _, j := range page {
					if seen[j.ID] {
						t.Errorf("by %q, descending %v, %s is there twice", sort, down, j.ID)
					}
					seen[j.ID] = true
				}
				if next == nil {
					break
				}
				f.After = *next
			}
			if len(seen) != 41 {
				t.Errorf("by %q, descending %v, the pages hold %d of 41", sort, down, len(seen))
			}
		}
	}
	for want, f := range map[int32]store.ScanFilter{20: {Library: "films"}, 5: {State: "failed"}, 11: {By: "admin"}, 12: {By: "watch"},
		10: {Changes: true}, 0: {Library: "films", By: "admin", State: "running"}} {
		if _, total, _, err := st.Scans(ctx, f); err != nil || total != want {
			t.Errorf("%+v matches %d, want %d: %v", f, total, want, err)
		}
	}
	page, _, next, err := st.Scans(ctx, store.ScanFilter{Sort: "added", Descending: true, First: 1})
	if err != nil || *page[0].Added != 3 {
		t.Fatalf("the most added first: %v %v", page, err)
	}
	for _, after := range []string{*next, "x", "e30"} {
		if _, _, _, err := st.Scans(ctx, store.ScanFilter{Sort: "gone", After: after}); !errors.Is(err, store.ErrBadCursor) {
			t.Errorf("a cursor of another order, %q: %v", after, err)
		}
	}
}

// The pages of a scan's files hold each once, by path, whatever is in it, and
// the same path in two folders twice.
func TestLC6ThePagesOfAScansFiles(t *testing.T) {
	ctx := context.Background()
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	job, _, err := st.StartLibraryScan(ctx, "films", model.ScanByService, "h/1")
	if err != nil {
		t.Fatal(err)
	}
	long, item := strings.Repeat("a", 700), "m1"
	files := []store.ScanFile{{Path: "b.mkv", Outcome: "added", Kind: "added", ItemID: &item}, {Folder: "archive:/x", Path: "b.mkv", Outcome: "gone", Kind: "gone", ItemID: &item}}
	for i := range 9 {
		files = append(files, store.ScanFile{Path: long + fmt.Sprint(9-i), Outcome: "passed", Kind: model.ScanCopy})
	}
	files = append(files, store.ScanFile{Path: "Ä 100%_a.mkv", Outcome: "passed", Kind: model.ScanUnreadable},
		store.ScanFile{Path: `B\c.mkv`, Outcome: "changed", Kind: model.ScanBack})
	if runs, err := st.ListScanFiles(ctx, job.ID, store.ScanCounts{}, 0, files); err != nil || !runs {
		t.Fatal(runs, err)
	}
	for _, size := range []int32{1, 2, 5, 200} {
		var got []string
		f := store.ScanFileFilter{Scan: job.ID, First: size}
		for {
			page, next, err := st.ScanFiles(ctx, f)
			if err != nil {
				t.Fatal(err)
			}
			for _, x := range page {
				got = append(got, x.Folder+strings.ReplaceAll(x.Path, long, "long"))
			}
			if next == nil {
				break
			}
			f.After = *next
		}
		if s := strings.Join(got, " | "); s != `B\c.mkv | long1 | long2 | long3 | long4 | long5 | long6 | long7 | long8 | long9 | b.mkv | archive:/xb.mkv | Ä 100%_a.mkv` {
			t.Errorf("%d at a time: %s", size, s)
		}
	}
	for want, f := range map[int32]store.ScanFileFilter{2: {Search: "MKV b.m"}, 1: {Search: "archive b"}, 9: {Show: "passed", Search: "aaa"},
		3: {Search: "%_"}, 0: {Search: "b.mkv nothing"}} {
		f.Scan = job.ID
		if want == 3 {
			want = 1 // % and _ are letters like others
		}
		if n, err := st.CountScanFiles(ctx, f); err != nil || n != want {
			t.Errorf("%+v matches %d, want %d: %v", f, n, want, err)
		}
	}
	if n, err := st.CountScanFiles(ctx, store.ScanFileFilter{Scan: job.ID, Search: `b\c`}); err != nil || n != 1 {
		t.Errorf("a backslash matches %d, %v", n, err)
	}
	page, _, err := st.ScanFiles(ctx, store.ScanFileFilter{Scan: job.ID, Show: "added"})
	if err != nil || len(page) != 1 || *page[0].Title != "Sintel" || *page[0].Reason != "Taken in as “Sintel”." {
		t.Errorf("a file taken in: %+v, %v", page, err)
	}
	if _, _, err := st.ScanFiles(ctx, store.ScanFileFilter{Scan: job.ID, After: "x"}); !errors.Is(err, store.ErrBadCursor) {
		t.Errorf("no cursor: %v", err)
	}
	if err := st.EndScan(ctx, job.ID, store.ScanCounts{}, store.ScanJobResult{Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if runs, err := st.ListScanFiles(ctx, job.ID, store.ScanCounts{}, 99, files[:1]); err != nil || runs {
		t.Errorf("files are listed of a scan that ended: %v %v", runs, err)
	}
}

// What the migration and a scan's list cost on a catalog of 100,000 titles;
// measured only when asked for.
func TestLC6WhatItCosts(t *testing.T) {
	if os.Getenv("KATALOG_TEST_COSTS") == "" {
		t.Skip("set KATALOG_TEST_COSTS to measure")
	}
	ctx := context.Background()
	st := storetest.OpenBeforeLibraries(t)
	if err := st.EnsureLibraries(ctx); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat)
		SELECT 'm' || n, 'movie', 'Film ' || n, now(), now() FROM generate_series(1, 100000) n`)
	// Two rows of each title, its file and its package.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind)
		SELECT gen_random_uuid()::varchar, 'm' || (1 + n / 2), '/share/media/films/Big Buck Bunny ' || n || ' (2008)/Big Buck Bunny ' || n || ' (2008) 2160p.mkv',
			n, n % 2 = 0, CASE n % 2 WHEN 0 THEN 'primary' ELSE 'packaged' END FROM generate_series(0, 199999) n`)
	storetest.Exec(t, st, `ANALYZE com_nalet_katalog_playbackassets`)
	for range 3 {
		tx, err := st.Pool().Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if _, err := tx.Exec(ctx, migrations.LibraryScans); err != nil {
			t.Fatal(err)
		}
		t.Logf("migration 066 on 100,000 titles with 200,000 assets: %s", time.Since(start))
		_ = tx.Rollback(ctx)
	}
	if err := st.EnsureLibraryScans(ctx); err != nil {
		t.Fatal(err)
	}
	job, _, err := st.StartLibraryScan(ctx, "films", model.ScanByService, "h/1")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	var batch []store.ScanFile
	for i := range 30000 {
		item := fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
		batch = append(batch, store.ScanFile{Path: fmt.Sprintf("Big Buck Bunny %d (2008)/Big Buck Bunny %d (2008) 2160p.mkv", i, i),
			Outcome: "added", Kind: "added", ItemID: &item})
		if len(batch) == 500 {
			if _, err := st.ListScanFiles(ctx, job.ID, store.ScanCounts{}, int32(i-499), batch); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	t.Logf("30,000 files listed in %s: table %d bytes, index %d bytes, hash index of the assets %d bytes", time.Since(start),
		storetest.Count(t, st, `SELECT pg_table_size('com_nalet_katalog_scanfiles')`),
		storetest.Count(t, st, `SELECT pg_indexes_size('com_nalet_katalog_scanfiles')`),
		storetest.Count(t, st, `SELECT pg_relation_size('idx_playbackassets_path')`))
}
