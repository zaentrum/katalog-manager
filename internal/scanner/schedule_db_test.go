package scanner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C7 of the specification: scans on a schedule.

// scheduleOf is the schedule of an instance, which looks when the test has it
// look, on a catalog that keeps no watches (migration 068): then no folder is
// watched, and the schedule is all there is. The database's time is shifted by
// ahead.
func scheduleOf(t *testing.T, s *Scanner, ahead time.Duration) *schedule {
	t.Helper()
	storetest.Exec(t, s.st, `DROP TABLE IF EXISTS com_nalet_katalog_librarywatches`)
	s.zone, s.clock = time.UTC, func(now time.Time) time.Time { return now.Add(ahead) }
	d := &schedule{s: s}
	t.Cleanup(func() {
		d.drop()
		s.Stop(10 * time.Second)
	})
	return d
}

// quiet waits until no scan runs, and answers every scan, the oldest first:
// "library trigger startedby status".
func quiet(t *testing.T, st *store.Store) string {
	t.Helper()
	allEnd(t, st)
	return scansOf(t, st)
}

func allEnd(t *testing.T, st *store.Store) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status = 'running'`) > 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the scans did not end")
		}
	}
}

func scansOf(t *testing.T, st *store.Store) (all string) {
	t.Helper()
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(concat_ws(' ', COALESCE(library_id, '-'), trigger,
		'(' || startedby || ')', status), E'\n' ORDER BY startedat, id), '') FROM com_nalet_katalog_scanjobs`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

// scannedBefore writes a full scan of the library that ended ago before now,
// with that status.
func scannedBefore(t *testing.T, st *store.Store, library string, ago time.Duration, status string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat, library_id, scope, trigger, startedby)
		VALUES (gen_random_uuid()::varchar, 'nfs', $3, now() - make_interval(secs => $2 + 60), now() - make_interval(secs => $2), $1, 'full', 'admin', 'anna')`,
		library, ago.Seconds(), status)
}

func setMode(t *testing.T, st *store.Store, id, mode string, every int) {
	t.Helper()
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_libraries SET scanmode = $2, scaninterval = $3, modifiedat = now() - interval '30 days' WHERE id = $1`, id, mode, every)
}

// setNight has the nightly hour lie by from now on, in UTC.
func setNight(t *testing.T, st *store.Store, by time.Duration) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('night', 'scan.nightly', $1)`,
		time.Now().Add(by).UTC().Format("15:04"))
}

func TestLC7ALibraryIsScannedItsIntervalAfterItsLastFullScanEnded(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "schedule", 30)
	scannedBefore(t, f.st, "films", 29*time.Minute, "done")
	d := scheduleOf(t, f.s, 0)
	ctx := context.Background()
	if d.look(ctx); quiet(t, f.st) != "films admin (anna) done" {
		t.Errorf("29 minutes after the last scan:\n%s", scansOf(t, f.st))
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET finishedat = finishedat - interval '61 seconds'`)
	want := "films admin (anna) done\nfilms schedule (the schedule) done"
	if d.look(ctx); quiet(t, f.st) != want || f.titlesOf(t, "films") != 1 {
		t.Errorf("30 minutes after the last scan:\n%s\nwant\n%s", scansOf(t, f.st), want)
	}
	if d.look(ctx); quiet(t, f.st) != want {
		t.Errorf("once it is scanned:\n%s", scansOf(t, f.st))
	}
}

// A library that is watched is scanned once each night, a night that went by
// while the service was down once, and one with the mode manual never.
func TestLC7AWatchedLibraryIsScannedEveryNight(t *testing.T) {
	f, _ := films(t, sintel)
	addFolder(t, f.st, "kids", "shows", "/kids")
	setMode(t, f.st, "films", "watch", 60)
	setMode(t, f.st, "kids", "manual", 60)
	for _, l := range []string{"films", "kids"} {
		scannedBefore(t, f.st, l, 23*time.Hour, "done")
	}
	setNight(t, f.st, 10*time.Minute)
	ctx := context.Background()
	d := scheduleOf(t, f.s, 0)
	before := scansOf(t, f.st)
	if d.look(ctx); quiet(t, f.st) != before {
		t.Errorf("before the hour:\n%s", scansOf(t, f.st))
	}
	d.s.clock = func(now time.Time) time.Time { return now.Add(11 * time.Minute) }
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET finishedat = finishedat - interval '3 days'`)
	d.look(ctx)
	if n := strings.Count(quiet(t, f.st), "films nightly (the nightly scan) done"); n != 1 || strings.Contains(scansOf(t, f.st), "kids nightly") {
		t.Errorf("after the hour, three nights missed:\n%s", scansOf(t, f.st))
	}
	// The scan ended after the hour, by the shifted clock.
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_settings SET valuetext = $1 WHERE key = 'scan.nightly'`, time.Now().Add(-time.Minute).UTC().Format("15:04"))
	after := scansOf(t, f.st)
	if d.look(ctx); quiet(t, f.st) != after {
		t.Errorf("a second time in one night:\n%s", scansOf(t, f.st))
	}
}

// The database of the release before the libraries, which holds titles: its
// update makes the first libraries with the mode manual, and no scan starts
// however long the service runs. While they are not made yet none starts either.
func TestLC7AnUpdateOfAnExistingCatalogStartsNoScan(t *testing.T) {
	ctx := context.Background()
	st := storetest.OpenBeforeLibraries(t)
	f := newShare(t, st)
	film := f.write(t, sintel)
	f.write(t, bunny)
	storetest.AddItem(t, st, "film", "movie", "Sintel", "")
	storetest.AddItem(t, st, "show", "series", "Pioneer One", "")
	storetest.AddItem(t, st, "episode", "episode", "Pilot", "show")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a', 'film', $1, true)`, film)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat)
		VALUES ('old', 'nfs', 'done', now() - interval '40 days', now() - interval '40 days')`)
	d := scheduleOf(t, f.s, 0)
	never := func(when string) {
		t.Helper()
		for _, ahead := range []time.Duration{0, 25 * time.Hour, 200 * time.Hour} {
			d.s.clock = func(now time.Time) time.Time { return now.Add(ahead) }
			d.look(ctx)
		}
		if allEnd(t, st); storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`) != 1 {
			t.Errorf("%s the catalog scans by itself", when)
		}
	}
	never("before the update")
	if err := st.EnsureLibraries(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureLibraryScans(ctx); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_libraries WHERE scanmode = 'manual'`); n != 2 {
		t.Fatalf("%d libraries are scanned by hand alone, want 2", n)
	}
	never("after the update")

	// 061 is in place and 062 is not: the titles have no library yet.
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_items DISABLE TRIGGER USER`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET library_id = NULL`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_libraryfolders`)
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_libraries`)
	d.ready = false
	never("before the first libraries are made")
}

// The databases of the release before the libraries that have no library after
// the update: one of songs alone, and one that was scanned and holds no title.
// Neither is a new install, and no scan starts.
func TestLC7AnUpdateOfACatalogThatGetsNoLibraryStartsNoScan(t *testing.T) {
	ctx := context.Background()
	for what, holds := range map[string]func(*testing.T, *legacy){
		"songs alone, never scanned": func(t *testing.T, f *legacy) {
			storetest.AddItem(t, f.st, "song", "track", "A Song", "")
		},
		"no title, scanned before": func(t *testing.T, f *legacy) {
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, finishedat)
				VALUES ('old', 'nfs', 'done', now() - interval '200 days', now() - interval '200 days')`)
		},
	} {
		t.Run(what, func(t *testing.T) {
			f := newShare(t, storetest.OpenBeforeLibraries(t))
			f.write(t, sintel)
			holds(t, f)
			before := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`)
			for _, step := range []func(context.Context) error{f.st.EnsureLibraries, f.st.EnsureLibraryScans} {
				if err := step(ctx); err != nil {
					t.Fatal(err)
				}
			}
			d := scheduleOf(t, f.s, 0)
			for _, ahead := range []time.Duration{0, 25 * time.Hour, 200 * time.Hour} {
				d.s.clock = func(now time.Time) time.Time { return now.Add(ahead) }
				d.look(ctx)
			}
			if !d.leads {
				t.Fatal("the instance looks at nothing")
			}
			if allEnd(t, f.st); storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`) != before {
				t.Errorf("the catalog scans by itself:\n%s", scansOf(t, f.st))
			}
		})
	}
}

// A new install whose first files are songs is looked after still: a film that
// comes later is found by the next night's scan.
func TestLC7ANewInstallWithSongsIsStillLookedAfter(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	f.write(t, "music/A Song.flac")
	d := scheduleOf(t, f.s, 0)
	ctx := context.Background()
	d.look(ctx)
	if got := quiet(t, f.st); got != "- nightly (the nightly scan) done" || storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items`) != 1 {
		t.Fatalf("the scans are\n%s\nthe titles\n%s", got, f.titles(t))
	}
	f.write(t, sintel)
	d.s.clock = func(now time.Time) time.Time { return now.Add(25 * time.Hour) }
	if d.look(ctx); strings.Count(quiet(t, f.st), "- nightly") != 2 || f.titlesOf(t, "movies") != 1 {
		t.Errorf("a night later the scans are\n%s", scansOf(t, f.st))
	}
}

// A night's scan that waits is not lost as the library is renamed, and is as its
// scan mode is changed.
func TestLC7ARenamedLibraryKeepsTheNightThatWaits(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "watch", 60)
	scannedBefore(t, f.st, "films", 23*time.Hour, "done")
	setNight(t, f.st, -10*time.Minute)
	ctx := context.Background()
	set := func(c store.LibraryChange) {
		t.Helper()
		if _, err := f.st.UpdateLibrary(ctx, "films", c, "anna"); err != nil {
			t.Fatal(err)
		}
	}
	name, same, manual, watch := "Movies", "watch", "manual", "watch"
	set(store.LibraryChange{Name: &name, ScanMode: &same})
	d := scheduleOf(t, f.s, 0)
	if d.look(ctx); strings.Count(quiet(t, f.st), "films nightly (the nightly scan) done") != 1 {
		t.Errorf("renamed, the scans are\n%s", scansOf(t, f.st))
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_scanjobs WHERE trigger = 'nightly'`)
	set(store.LibraryChange{ScanMode: &manual})
	set(store.LibraryChange{ScanMode: &watch})
	if d.look(ctx); strings.Contains(quiet(t, f.st), "nightly") {
		t.Errorf("with a scan mode set just now the scans are\n%s", scansOf(t, f.st))
	}
}

// On an install without a library the catalog scans the default folder itself,
// makes the first library of each kind it finds, watched, and scans it.
func TestLC7AnInstallWithoutALibraryMakesTheFirstOnes(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	f.write(t, sintel)
	f.write(t, "series/Pioneer One/Pioneer One S01E01.mkv")
	d := scheduleOf(t, f.s, 0)
	ctx := context.Background()
	d.look(ctx)
	got := strings.Split(quiet(t, f.st), "\n")
	if len(got) != 3 || got[0] != "- nightly (the nightly scan) done" || f.titlesOf(t, "movies") != 1 || f.titlesOf(t, "shows") != 1 ||
		storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraries WHERE scanmode = 'watch'`) != 2 {
		t.Errorf("the scans are\n%s\nthe titles\n%s", strings.Join(got, "\n"), f.titles(t))
	}
	if d.look(ctx); len(strings.Split(quiet(t, f.st), "\n")) != 3 {
		t.Errorf("then:\n%s", scansOf(t, f.st))
	}
}

// Nothing lies in the default folder yet: it is looked at once a night, and not
// again and again.
func TestLC7AnEmptyInstallIsLookedAtOnceANight(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	d := scheduleOf(t, f.s, 0)
	for range 3 {
		d.look(context.Background())
		if got := quiet(t, f.st); got != "- nightly (the nightly scan) done" {
			t.Fatalf("the scans are\n%s", got)
		}
	}
}

// A scan that failed is one that ended: it is not started again before its time.
func TestLC7AFailedScanIsNotRepeatedAtOnce(t *testing.T) {
	f, _ := films(t, sintel)
	addFolder(t, f.st, "kids", "shows", "/kids")
	setMode(t, f.st, "films", "schedule", 30)
	setMode(t, f.st, "kids", "watch", 60)
	setNight(t, f.st, -10*time.Minute)
	scannedBefore(t, f.st, "films", time.Minute, "failed")
	scannedBefore(t, f.st, "kids", time.Minute, "failed")
	d := scheduleOf(t, f.s, 0)
	before := scansOf(t, f.st)
	if d.look(context.Background()); quiet(t, f.st) != before {
		t.Errorf("the scans are\n%s", scansOf(t, f.st))
	}
}

// The server's clock was a day ahead and is set back: a scan from that day holds
// up none, and the library is scanned once.
func TestLC7AScanFromAheadOfTheClockCountsForNothing(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "schedule", 30)
	scannedBefore(t, f.st, "films", 5*time.Hour, "done")
	scannedBefore(t, f.st, "films", -24*time.Hour, "done")
	d := scheduleOf(t, f.s, 0)
	for range 3 {
		d.look(context.Background())
		if n := strings.Count(quiet(t, f.st), "films schedule"); n != 1 {
			t.Fatalf("%d scans:\n%s", n, scansOf(t, f.st))
		}
	}
}

// A scan runs and ends after the question's now() and before the question sees the table:
// it counts, and the library is not scanned again at once. A transaction, whose
// now() is that of its begin, holds the two apart.
func TestLC7AScanThatEndsWhileItIsAskedCounts(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "schedule", 30)
	ctx := context.Background()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, heartbeatat, library_id, scope, trigger)
		VALUES ('runs', 'nfs', 'running', now(), now(), 'films', 'full', 'schedule')`)
	question, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = question.Rollback(ctx) }()
	if _, err := question.Exec(ctx, `SELECT now()`); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET status = 'done', startedat = clock_timestamp(), finishedat = clock_timestamp() WHERE id = 'runs'`)
	times, err := f.st.ScanTimes(ctx, question)
	if err != nil {
		t.Fatal(err)
	}
	is := times.Of[0]
	if is.Runs || is.Ended == nil || !is.Ended.After(times.Now) || is.Failed || is.Began == nil {
		t.Fatalf("at %s the library is %+v", times.Now, is)
	}
	if at, _, ok := library.NextScan(is, times.Now, library.Nightly{At: library.DefaultScanNightly}); !ok || !at.After(times.Now.Add(29*time.Minute)) {
		t.Errorf("the next scan is at %s, %v; asked at %s", at, ok, times.Now)
	}
}

// overlaps are the pairs of full scans the catalog started that ran at once.
const overlaps = `SELECT count(*) FROM com_nalet_katalog_scanjobs a JOIN com_nalet_katalog_scanjobs b ON a.id < b.id
	AND a.startedat < COALESCE(b.finishedat, 'infinity') AND b.startedat < COALESCE(a.finishedat, 'infinity')
	WHERE a.trigger IN ('schedule', 'nightly') AND b.trigger IN ('schedule', 'nightly')`

// Many libraries are due at once, and two instances run: one of them scans each
// library once, one after the other, the one due longest first.
func TestLC7ManyDueLibrariesAreScannedOneAfterTheOtherByOneInstance(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	var names []string
	for i, n := range []string{"e", "b", "d", "a", "c"} {
		addFolder(t, f.st, n, "movies", "/"+n)
		for _, film := range []string{sintel, bunny, steel} {
			writeTo(t, filepath.Dir(f.root), n+"/"+film)
		}
		setMode(t, f.st, n, "schedule", 60)
		scannedBefore(t, f.st, n, time.Duration(30-i)*time.Hour, "done")
		names = append(names, n)
	}
	storetest.Exec(t, f.st, `CREATE FUNCTION slowly() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(0.02); RETURN NEW; END $$`)
	storetest.Exec(t, f.st, `CREATE TRIGGER slowly BEFORE INSERT ON com_nalet_katalog_items FOR EACH ROW EXECUTE FUNCTION slowly()`)
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{}, 2)
	for _, s := range []*Scanner{f.s, f.another()} {
		s.scheduleEvery, s.zone = 5*time.Millisecond, time.UTC
		go func() {
			s.RunSchedule(ctx)
			over <- struct{}{}
		}()
		t.Cleanup(func() { s.Stop(10 * time.Second) })
	}
	const done = `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE trigger = 'schedule' AND status = 'done'`
	for end := time.Now().Add(30 * time.Second); storetest.Count(t, f.st, done) < 5 && time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
	}
	time.Sleep(50 * time.Millisecond)
	stop()
	<-over
	<-over
	var order string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT string_agg(library_id, ' ' ORDER BY startedat) FROM com_nalet_katalog_scanjobs WHERE trigger = 'schedule'`).Scan(&order); err != nil {
		t.Fatal(err)
	}
	if want := strings.Join(names, " "); order != want {
		t.Errorf("the libraries are scanned in the order %s, want %s", order, want)
	}
	if n := storetest.Count(t, f.st, overlaps); n != 0 {
		t.Errorf("%d pairs of scans ran at once", n)
	}
	if n := storetest.Count(t, f.st, `SELECT count(DISTINCT runner) FROM com_nalet_katalog_scanjobs WHERE trigger = 'schedule'`); n != 1 {
		t.Errorf("%d instances started scans", n)
	}
}

// endLock ends the session that holds the lock of the scans, as the database does
// when it restarts.
func endLock(t *testing.T, st *store.Store) {
	t.Helper()
	pid := storetest.Count(t, st, `SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND granted
		AND ((classid::bigint << 32) | objid::bigint) = hashtext('katalog-scans-by-itself/' || current_schema())::bigint`)
	storetest.Exec(t, st, `SELECT pg_terminate_backend($1)`, pid)
}

// The instance that starts the scans loses its connection in the middle of one:
// it starts nothing over it, another takes over, and starts no scan beside the
// one that runs. Once that has ended it goes on, and the first stays behind it.
func TestLC7ALostLockIsNoticedAndAnotherInstanceGoesOn(t *testing.T) {
	f, _ := films(t, sintel)
	addFolder(t, f.st, "kids", "shows", "/kids")
	writeTo(t, filepath.Dir(f.root), "kids/Pioneer One/Pioneer.One.S01E01.mkv")
	for i, l := range []string{"films", "kids"} {
		setMode(t, f.st, l, "schedule", 60)
		scannedBefore(t, f.st, l, time.Duration(9-i)*time.Hour, "done")
	}
	h := hold(f.s)
	ctx := context.Background()
	first, second := scheduleOf(t, f.s, 0), scheduleOf(t, f.another(), 0)
	first.look(ctx)
	h.wait(t)
	if second.look(ctx); second.leads {
		t.Fatal("two instances start scans")
	}
	said := logged(t)
	endLock(t, f.st)
	running := func() int {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE trigger = 'schedule'`)
	}
	for end := time.Now().Add(10 * time.Second); !second.leads && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		second.look(ctx)
	}
	if !second.leads || running() != 1 {
		t.Fatalf("the other instance starts scans now: %v; the scans are\n%s", second.leads, scansOf(t, f.st))
	}
	for range 2 {
		if first.look(ctx); first.leads || running() != 1 {
			t.Fatalf("the one that lost the lock starts scans still: %v; the scans are\n%s", first.leads, scansOf(t, f.st))
		}
	}
	if len(linesOf(said, "the lock of the scans the catalog starts by itself is lost")) != 1 {
		t.Errorf("the log says\n%s", said)
	}
	close(h.on)
	quiet(t, f.st)
	second.look(ctx)
	quiet(t, f.st)
	for _, d := range []*schedule{first, second} {
		d.look(ctx)
	}
	quiet(t, f.st)
	if n := storetest.Count(t, f.st, `SELECT count(DISTINCT library_id) * 10 + count(*) FROM com_nalet_katalog_scanjobs WHERE trigger = 'schedule' AND status = 'done'`); n != 22 {
		t.Errorf("the scans are\n%s", scansOf(t, f.st))
	}
}

// The session holds the lock no more and its connection lives, as behind a pooler
// that hands sessions about: the instance notices before it starts anything, and
// one of the two goes on alone.
func TestLC7ALockLostWithoutItsConnectionIsNoticed(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "manual", 60)
	ctx := context.Background()
	first, second := scheduleOf(t, f.s, 0), scheduleOf(t, f.another(), 0)
	first.look(ctx)
	if first.look(ctx); !first.leads {
		t.Fatal("the first starts no scans")
	}
	if _, err := first.lock.Q().Exec(ctx, `SELECT pg_advisory_unlock_all()`); err != nil {
		t.Fatal(err)
	}
	if second.look(ctx); !second.leads {
		t.Fatal("the lock is not free")
	}
	said := logged(t)
	setMode(t, f.st, "films", "schedule", 60)
	for range 2 {
		first.look(ctx)
	}
	if got := quiet(t, f.st); first.leads || got != "" {
		t.Errorf("the one that lost the lock starts scans still: %v; the scans are\n%s", first.leads, got)
	}
	if len(linesOf(said, "the lock of the scans the catalog starts by itself is lost")) != 1 {
		t.Errorf("the log says\n%s", said)
	}
	if second.look(ctx); quiet(t, f.st) != "films schedule (the schedule) done" {
		t.Errorf("the scans are\n%s", scansOf(t, f.st))
	}
}

// The database ends the lock's session when nothing is said over it for a while,
// as when the instance hangs, and those of the pool never.
func TestLC7TheLocksSessionEndsWhenItSaysNothing(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	lock, err := st.OpenScansLock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	var after, pool string
	if err := lock.Q().QueryRow(ctx, `SHOW idle_session_timeout`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool().QueryRow(ctx, `SHOW idle_session_timeout`).Scan(&pool); err != nil {
		t.Fatal(err)
	}
	if after != "2min" || pool != "0" {
		t.Errorf("the lock's session ends after %s, one of the pool after %s", after, pool)
	}
}

// The host of the instance that scans is gone: its job says running. Nothing is
// scanned beside it until it is taken for lost, and then it is not begun again at
// once.
func TestLC7AKilledInstancesScanIsWaitedForAndNotRepeated(t *testing.T) {
	f, _ := films(t, sintel)
	addFolder(t, f.st, "kids", "shows", "/kids")
	for _, l := range []string{"films", "kids"} {
		setMode(t, f.st, l, "schedule", 60)
		scannedBefore(t, f.st, l, 9*time.Hour, "done")
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, heartbeatat, runner, library_id, scope, trigger, startedby)
		VALUES ('killed', 'nfs', 'running', now(), now(), 'gone/1', 'films', 'full', 'schedule', 'the schedule')`)
	d := scheduleOf(t, f.s, 0)
	ctx := context.Background()
	if d.look(ctx); strings.Contains(scansOf(t, f.st), "kids schedule") {
		t.Errorf("beside a scan of another instance:\n%s", scansOf(t, f.st))
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET status = 'failed', finishedat = now() WHERE id = 'killed'`)
	for range 3 {
		d.look(ctx)
		quiet(t, f.st)
	}
	if got := scansOf(t, f.st); strings.Count(got, "films schedule") != 1 || strings.Count(got, "kids schedule (the schedule) done") != 1 {
		t.Errorf("once it is taken for lost:\n%s", got)
	}
}

// Whoever asks for a scan waits for none the catalog started, and the schedule
// starts none of a library that is being scanned.
func TestLC7AScanSomeoneAsksForWaitsForNone(t *testing.T) {
	f, _ := films(t, sintel)
	addFolder(t, f.st, "kids", "shows", "/kids")
	setMode(t, f.st, "films", "schedule", 60)
	h := hold(f.s)
	d := scheduleOf(t, f.s, 0)
	ctx := context.Background()
	d.look(ctx)
	h.wait(t)
	other := f.another()
	t.Cleanup(func() { other.Stop(10 * time.Second) })
	kids, err := other.TriggerLibrary(ctx, "kids", model.ScanByAdmin("anna"))
	if err != nil {
		t.Fatal(err)
	}
	if job := ended(t, f.st, kids); job.Status != "done" {
		t.Errorf("the scan asked for is %s", job.Status)
	}
	d.look(ctx)
	close(h.on)
	if got := quiet(t, f.st); strings.Count(got, "films") != 1 {
		t.Errorf("the scans are\n%s", got)
	}
}

// The lock takes no connection of the pool's: with a pool of one the scans the
// catalog starts run to their end.
func TestLC7TheLockHoldsNoConnectionOfThePool(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	f.write(t, sintel)
	f.write(t, "series/Pioneer One/Pioneer One S01E01-E02.mkv")
	cfg, err := pgxpool.ParseConfig(f.st.Pool().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	one, err := store.New(context.Background(), cfg.ConnString()+map[bool]string{true: "&", false: "?"}[strings.Contains(cfg.ConnString(), "?")]+"pool_max_conns=1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	s := New(one, f.s.cfg, processing.New(one.Pool()), nil)
	d := scheduleOf(t, s, 0)
	if n := one.Pool().Stat().MaxConns(); n != 1 {
		t.Fatalf("the pool has %d connections", n)
	}
	// All of the pool is in use: the scan is started over the lock's connection.
	busy, err := one.Pool().Acquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	d.look(context.Background())
	started := scansOf(t, f.st)
	busy.Release()
	if d.lock == nil || !d.leads || started != "- nightly (the nightly scan) running" {
		t.Fatalf("the lock is taken: %v; the scans are %q", d.leads, started)
	}
	if got := quiet(t, f.st); strings.Count(got, "done") != 3 {
		t.Errorf("the scans are\n%s", got)
	}
}

// The service stops: the lock is free at once, and the scan it cut short says so.
func TestLC7AStopGivesTheLockBack(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "schedule", 60)
	h := hold(f.s)
	scheduleOf(t, f.s, 0)
	over := make(chan struct{})
	go func() { f.s.RunSchedule(context.Background()); close(over) }()
	h.wait(t)
	stopped := make(chan struct{})
	go func() { f.s.Stop(10 * time.Second); close(stopped) }()
	<-f.s.life.Done()
	close(h.on)
	<-stopped
	<-over
	d := scheduleOf(t, f.another(), 0)
	if d.look(context.Background()); !d.leads {
		t.Error("the lock is not free")
	}
	if got := quiet(t, f.st); got != "films schedule (the schedule) failed" {
		t.Errorf("the scans are\n%s", got)
	}
}

// scan.nightly that is no time of day is its default, said once.
func TestLC7ASettingThatIsNoTimeOfDay(t *testing.T) {
	f, _ := films(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('night', 'scan.nightly', 'late')`)
	n, why, err := library.ReadNightly(context.Background(), f.st.Pool())
	if err != nil || n.At != library.DefaultScanNightly || why == "" {
		t.Errorf("read as %s, %q, %v", n.At, why, err)
	}
	said := logged(t)
	d := scheduleOf(t, f.s, 0)
	for range 3 {
		d.look(context.Background())
	}
	quiet(t, f.st)
	if len(linesOf(said, "scan.nightly")) != 1 {
		t.Errorf("the log says\n%s", said)
	}
}

// What the service lets pass: a night's folder that is away marks nothing gone,
// by the scan's own rule.
func TestLC7ANightlyScanOfAFolderThatIsAwayMarksNothing(t *testing.T) {
	f, dir := films(t, sintel, bunny)
	setMode(t, f.st, "films", "schedule", 60)
	d := scheduleOf(t, f.s, 0)
	d.look(context.Background())
	quiet(t, f.st)
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET finishedat = finishedat - interval '2 hours'`)
	d.look(context.Background())
	if got := quiet(t, f.st); strings.Count(got, "films schedule (the schedule) done") != 2 || missing(t, f.st, dir) != "" {
		t.Errorf("the scans are\n%s\nand mark %q", got, missing(t, f.st, dir))
	}
}
