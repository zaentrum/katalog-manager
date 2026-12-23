package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/folderwatch"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change L.C8 of the specification: scans as files arrive.

// watchOf is an instance that starts scans by itself and watches folders, when
// the test has it look.
func watchOf(t *testing.T, s *Scanner) *schedule {
	t.Helper()
	s.zone, s.scheduleEvery = time.UTC, 10*time.Millisecond
	d := &schedule{s: s}
	t.Cleanup(func() {
		d.drop()
		s.Stop(10 * time.Second)
	})
	return d
}

// watchedFilms is a library films with the files names that is watched, was
// scanned 20 hours ago and has its night in two hours. New files are taken at
// once.
func watchedFilms(t *testing.T, names ...string) (f *legacy, dir string) {
	t.Helper()
	f, dir = films(t, names...)
	setMode(t, f.st, "films", "watch", 60)
	setNight(t, f.st, 2*time.Hour)
	setSettle(t, f.st, "0")
	scannedBefore(t, f.st, "films", 20*time.Hour, "done")
	return f, dir
}

func setSettle(t *testing.T, st *store.Store, v string) {
	t.Helper()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('settle', 'scan.settle', $1)
		ON CONFLICT (id) DO UPDATE SET valuetext = excluded.valuetext`, v)
}

// until has the instances look until it is so, and no scan runs.
func until(t *testing.T, what string, is func() bool, all ...*schedule) {
	t.Helper()
	st := all[0].s.st
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		for _, d := range all {
			d.look(context.Background())
		}
		if storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE status = 'running' AND runner IS NOT NULL`) == 0 && is() {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("not %s; the scans are\n%s\nthe watches\n%s", what, scansOf(t, st), watchesOf(t, st))
		}
	}
}

// aWhile has the instances look for a while, in which nothing is to happen.
func aWhile(t *testing.T, all ...*schedule) {
	t.Helper()
	for range 30 {
		for _, d := range all {
			d.look(context.Background())
		}
		time.Sleep(10 * time.Millisecond)
	}
	allEnd(t, all[0].s.st)
}

// watchesOf are the watches as the catalog keeps them: "library state note".
func watchesOf(t *testing.T, st *store.Store) (all string) {
	t.Helper()
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(concat_ws(' ', NULLIF(library_id, ''), state, note), E'\n' ORDER BY library_id), '')
		FROM com_nalet_katalog_librarywatches`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	return all
}

const startup = "films startup (the catalog, after it started) done"

// begun has the instance watch the library films, scanned once since.
func begun(t *testing.T, d *schedule) {
	t.Helper()
	until(t, "watched and scanned since", func() bool {
		return watchesOf(t, d.s.st) == "films on" && strings.Contains(scansOf(t, d.s.st), startup)
	}, d)
}

// changes are the scans of reported files, "status: its files", the oldest first.
func changes(t *testing.T, st *store.Store) (out []string) {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `SELECT id, status FROM com_nalet_katalog_scanjobs WHERE scope = 'changes' AND trigger = 'watch' ORDER BY startedat`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			t.Fatal(err)
		}
		out = append(out, status+": "+strings.ReplaceAll(listed(t, st, id), "\n", ", "))
	}
	return out
}

// listedIn reports whether one of the scans of reported files lists the line.
func listedIn(t *testing.T, st *store.Store, line string) func() bool {
	return func() bool { return strings.Contains(strings.Join(changes(t, st), "\n"), line) }
}

func full(t *testing.T, st *store.Store) int {
	return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE scope = 'full' AND trigger <> 'admin'`)
}

// The library is scanned in full once as the service starts, and then what
// arrives, changes and goes, as reported, and nothing else.
func TestLC8AFileIsScannedAsItArrivesChangesAndGoes(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	if aWhile(t, d); full(t, f.st) != 1 || len(changes(t, f.st)) != 0 {
		t.Errorf("nothing changed, and the scans are\n%s", scansOf(t, f.st))
	}
	writeTo(t, dir, bunny)
	until(t, "taken in", listedIn(t, f.st, "added added media:/films/"+bunny), d)
	if f.titlesOf(t, "films") != 2 {
		t.Errorf("the titles are\n%s", f.titles(t))
	}
	if err := os.WriteFile(filepath.Join(dir, bunny), []byte("another cut"), 0o644); err != nil {
		t.Fatal(err)
	}
	until(t, "changed", listedIn(t, f.st, "changed changed media:/films/"+bunny), d)
	if err := os.Remove(filepath.Join(dir, bunny)); err != nil {
		t.Fatal(err)
	}
	// The film's own folder is left without a file, as a disk that is away leaves
	// it: the scan's rule does not call it gone.
	until(t, "looked at", listedIn(t, f.st, "folder-unavailable media:/films/"+filepath.Dir(bunny)), d)
	if err := os.Remove(filepath.Join(dir, filepath.Dir(bunny))); err != nil {
		t.Fatal(err)
	}
	until(t, "gone", listedIn(t, f.st, "gone gone media:/films/"+bunny), d)
	if missing(t, f.st, dir) != bunny || f.titlesOf(t, "films") != 2 {
		t.Errorf("missing: %q, the titles\n%s", missing(t, f.st, dir), f.titles(t))
	}
	if strings.Contains(strings.Join(changes(t, f.st), "\n"), "Sintel") || full(t, f.st) != 1 {
		t.Errorf("the scans of changes list\n%s\nthe scans are\n%s", strings.Join(changes(t, f.st), "\n"), scansOf(t, f.st))
	}
}

// A folder that is moved out takes its titles' files with it, and brings them
// back; what the scan did not hear of stays as it is.
func TestLC8AFolderThatIsMovedOutAndBack(t *testing.T) {
	f, dir := watchedFilms(t, sintel, bunny, steel)
	d := watchOf(t, f.s)
	begun(t, d)
	away := filepath.Join(filepath.Dir(f.root), "elsewhere")
	if err := os.Rename(filepath.Join(dir, filepath.Dir(bunny)), away); err != nil {
		t.Fatal(err)
	}
	until(t, "gone", func() bool { return missing(t, f.st, dir) == bunny }, d)
	if err := os.Rename(away, filepath.Join(dir, filepath.Dir(bunny))); err != nil {
		t.Fatal(err)
	}
	until(t, "back", listedIn(t, f.st, "changed back media:/films/"+bunny), d)
	if missing(t, f.st, dir) != "" || f.titlesOf(t, "films") != 3 {
		t.Errorf("missing: %q, the titles\n%s", missing(t, f.st, dir), f.titles(t))
	}
}

// A file that is still being copied is not scanned before it was quiet for
// scan.settle, and is taken in by the first scan of it.
func TestLC8AFileBeingCopiedIsLeftUntilItIsQuiet(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	setSettle(t, f.st, "2s")
	d := watchOf(t, f.s)
	begun(t, d)
	path := writeTo(t, dir, bunny)
	var last time.Time
	for range 12 {
		w, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.WriteString("more"); err != nil {
			t.Fatal(err)
		}
		last = time.Now()
		w.Close()
		d.look(context.Background())
		time.Sleep(250 * time.Millisecond)
	}
	if got := changes(t, f.st); len(got) > 0 {
		t.Errorf("scanned while it was copied: %v", got)
	}
	until(t, "taken in", func() bool { return len(changes(t, f.st)) > 0 }, d)
	if since := time.Since(last); since < 2*time.Second {
		t.Errorf("scanned %s after its last word", since)
	}
	if got := fmt.Sprint(changes(t, f.st)); got != "[done: added added media:/films/"+bunny+"]" {
		t.Errorf("the scans of changes are %s", got)
	}
}

// A subtitle file that arrives after its film is given to it, and a trailer to
// its film; the scan of a trailer hides no other extra.
func TestLC8WhatArrivesBesideAFilm(t *testing.T) {
	f, dir := watchedFilms(t, sintel, "Sintel (2010)/trailers/First.mkv")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('extras', 'extras.scan', 'on')`)
	d := watchOf(t, f.s)
	begun(t, d)
	writeTo(t, dir, "Sintel (2010)/Sintel (2010).en.srt")
	until(t, "given its subtitles", func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_subtitleassets WHERE lang = 'en'`) == 1
	}, d)
	if err := os.Rename(filepath.Join(dir, "Sintel (2010)/trailers/First.mkv"), filepath.Join(filepath.Dir(f.root), "First.mkv")); err != nil {
		t.Fatal(err)
	}
	writeTo(t, dir, "Sintel (2010)/trailers/Second.mkv")
	until(t, "given its trailer", func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE sourcepath LIKE '%/Second.mkv'`) == 1
	}, d)
	if f.titlesOf(t, "films") != 1 {
		t.Errorf("the titles are\n%s", f.titles(t))
	}
	// What such a scan did not meet it does not look for: that is the full scan's.
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE sourcepath LIKE '%/First.mkv' AND state <> 'missing'`); n != 1 {
		t.Errorf("%d extras besides the one that arrived", n)
	}
}

// A night that was missed and the scan after the start are one scan: the watch
// begins before it.
func TestLC8AMissedNightAndTheStartAreOneScan(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "watch", 60)
	setNight(t, f.st, 2*time.Hour)
	scannedBefore(t, f.st, "films", 40*time.Hour, "done")
	d := watchOf(t, f.s)
	until(t, "scanned", func() bool { return watchesOf(t, f.st) == "films on" && full(t, f.st) == 1 }, d)
	d.s.clock = func(now time.Time) time.Time { return now.Add(11 * time.Minute) }
	if aWhile(t, d); full(t, f.st) != 1 {
		t.Errorf("the scans are\n%s", scansOf(t, f.st))
	}
}

// Reports that were lost, and a scan of reported files that failed: the library
// is read in full, not sooner than ten minutes after it was.
func TestLC8LostReportsAreAFullScan(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	l := d.watches["films"]
	writeTo(t, dir, bunny)
	l.mu.Lock()
	time.Sleep(200 * time.Millisecond) // the report is in
	l.w.Lose()
	l.mu.Unlock()
	since := l.is.Since
	until(t, "said to be lost", func() bool { return watchesOf(t, f.st) == "films unavailable "+watchLost }, d)
	d.s.clock = func(now time.Time) time.Time { return now.Add(61 * time.Second) }
	until(t, "said to be watched anew", func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_librarywatches WHERE state = 'on' AND since > $1`, since) == 1
	}, d)
	if aWhile(t, d); full(t, f.st) != 1 || f.titlesOf(t, "films") != 1 {
		t.Errorf("read in full again at once:\n%s", scansOf(t, f.st))
	}
	d.s.clock = func(now time.Time) time.Time { return now.Add(11 * time.Minute) }
	until(t, "read in full", func() bool { return strings.Contains(scansOf(t, f.st), "films watch (a file change) done") }, d)
	d.s.clock = func(now time.Time) time.Time { return now }
	if f.titlesOf(t, "films") != 2 || full(t, f.st) != 2 {
		t.Errorf("the titles are\n%s\nthe scans\n%s", f.titles(t), scansOf(t, f.st))
	}

	// The scan of what was reported fails: the catalog can't say where files are.
	since = d.watches["films"].is.Since
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN createdat TO madeat`)
	l.w.Again([]string{filepath.Join(dir, steel)})
	for end := time.Now().Add(10 * time.Second); len(changes(t, f.st)) == 0 && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		d.look(context.Background())
	}
	allEnd(t, f.st)
	storetest.Exec(t, f.st, `ALTER TABLE com_nalet_katalog_libraryfolders RENAME COLUMN madeat TO createdat`)
	until(t, "said to be lost", func() bool { return watchesOf(t, f.st) == "films unavailable "+watchLost }, d)
	d.s.clock = func(now time.Time) time.Time { return now.Add(3 * time.Minute) }
	until(t, "to be read in full", func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_librarywatches WHERE state = 'on' AND since > $1`, since) == 1
	}, d)
	if got := changes(t, f.st); len(got) != 1 || got[0] != "failed: " {
		t.Errorf("the scans of changes are %v", got)
	}
}

// The report of a folder that came was lost, so it is not watched: the watch is
// begun anew, and what arrives in that folder later is taken in too.
func TestLC8AFolderWhoseReportWasLostIsWatched(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	const lost = "Big Buck Bunny (2008)"
	opened := atomic.Int32{}
	f.s.openWatch = func(ctx context.Context, dirs, skip []string, takes func(string) bool) (*folderwatch.Watch, error) {
		if opened.Add(1) == 1 { // the first hears nothing of the folder
			skip = append(skip, filepath.Join(dir, lost))
		}
		return folderwatch.Open(ctx, dirs, skip, takes)
	}
	d := watchOf(t, f.s)
	begun(t, d)
	writeTo(t, dir, lost+"/one.mkv")
	if aWhile(t, d); f.titlesOf(t, "films") != 1 {
		t.Fatal("the folder was heard of")
	}
	since := d.watches["films"].is.Since
	d.watches["films"].w.Lose()
	until(t, "said to be lost", func() bool { return watchesOf(t, f.st) == "films unavailable "+watchLost }, d)
	d.s.clock = func(now time.Time) time.Time { return now.Add(61 * time.Second) }
	until(t, "watched anew", func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_librarywatches WHERE state = 'on' AND since > $1`, since) == 1
	}, d)
	d.s.clock = func(now time.Time) time.Time { return now.Add(11 * time.Minute) }
	until(t, "read in full", func() bool { return full(t, f.st) == 2 && f.titlesOf(t, "films") == 2 }, d)
	d.s.clock = func(now time.Time) time.Time { return now }
	writeTo(t, dir, lost+"/two.mkv")
	until(t, "taken in", listedIn(t, f.st, lost+"/two.mkv"), d)
	if aWhile(t, d); full(t, f.st) != 2 || opened.Load() != 2 {
		t.Errorf("watched %d times; the scans are\n%s", opened.Load(), scansOf(t, f.st))
	}
}

// A time a little before the loss, as two looks may tell it, does not end the
// rest; a clock that was set back does.
func TestLC8TheRestAfterALossAndTheClock(t *testing.T) {
	now := time.Now()
	var l losses
	l.add(now, time.Hour)
	for by, over := range map[time.Duration]bool{0: false, -time.Second: false, 59 * time.Second: false, time.Minute: true, -time.Hour: true} {
		if l.over(now.Add(by)) != over {
			t.Errorf("%s after the loss the rest is over: %v", by, !over)
		}
	}
}

// Reports are lost again and again: the folders are watched anew after a minute,
// then after twice as long each time, at most as long as the library rests
// between two full scans while it can't be watched. An hour without a loss makes
// it a minute again.
func TestLC8ReportsLostAgainAndAgainHaveTheFoldersRestLonger(t *testing.T) {
	f, _ := watchedFilms(t, sintel)
	opened := atomic.Int32{}
	f.s.openWatch = func(ctx context.Context, dirs, skip []string, takes func(string) bool) (*folderwatch.Watch, error) {
		opened.Add(1)
		return folderwatch.Open(ctx, dirs, skip, takes)
	}
	d := watchOf(t, f.s)
	begun(t, d)
	// A scan of another library runs all the time, so that none is started of this
	// one, whose last scan stays as long as is set below.
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, heartbeatat, library_id, scope, trigger)
		VALUES ('other', 'nfs', 'running', now(), now(), 'other', 'full', 'schedule')`)
	looks := func() {
		for range 20 {
			d.look(context.Background())
			time.Sleep(10 * time.Millisecond)
		}
	}
	ahead := func(by time.Duration) { d.s.clock = func(now time.Time) time.Time { return now.Add(by) } }
	for i, c := range []struct {
		took, at, rests time.Duration // the last full scan, the clock at the loss, the folders
	}{
		{30 * time.Minute, 0, time.Minute},
		{30 * time.Minute, 0, 2 * time.Minute},
		{30 * time.Minute, 0, 4 * time.Minute},
		{30 * time.Minute, 0, 8 * time.Minute},
		{30 * time.Minute, 0, 16 * time.Minute},
		{30 * time.Minute, 0, 32 * time.Minute},
		{30 * time.Minute, 0, 64 * time.Minute},               // of 5 hours at most
		{time.Minute, 0, time.Hour},                           // of an hour
		{time.Minute, 119 * time.Minute, time.Hour},           // 59 minutes after the last rest
		{time.Minute, (119 + 121) * time.Minute, time.Minute}, // 61 minutes after it
	} {
		ahead(c.at)
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET startedat = finishedat - make_interval(secs => $1) WHERE id <> 'other'`, c.took.Seconds())
		looks()
		n := opened.Load()
		d.watches["films"].w.Lose()
		until(t, "said to be lost", func() bool { return watchesOf(t, f.st) == "films unavailable "+watchLost }, d)
		ahead(c.at + c.rests - 20*time.Second)
		if looks(); opened.Load() != n || watchesOf(t, f.st) != "films unavailable "+watchLost {
			t.Fatalf("loss %d: watched anew before %s; the watches are\n%s", i+1, c.rests, watchesOf(t, f.st))
		}
		ahead(c.at + c.rests + time.Second)
		until(t, fmt.Sprintf("watched anew %s after loss %d", c.rests, i+1), func() bool { return watchesOf(t, f.st) == "films on" }, d)
		if opened.Load() != n+1 {
			t.Errorf("loss %d: watched anew %d times", i+1, opened.Load()-n)
		}
	}
}

// A file that can't be read as it arrives, and one the database takes in only
// later, are tried again with the next scan of reported paths, and start none
// themselves.
func TestLC8AFileThatFailedIsTriedWithTheNext(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	closed := filepath.Join(dir, "Tears of Steel (2012).mkv")
	if err := os.WriteFile(closed, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	until(t, "passed over", listedIn(t, f.st, "passed unreadable"), d)
	storetest.Exec(t, f.st, `CREATE FUNCTION refuses() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'for a moment'; END $$`)
	storetest.Exec(t, f.st, `CREATE TRIGGER refuses BEFORE INSERT ON com_nalet_katalog_items FOR EACH ROW EXECUTE FUNCTION refuses()`)
	writeTo(t, dir, bunny)
	until(t, "refused", func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE scope = 'changes' AND errormessage LIKE '1 file could%'`) > 0
	}, d)
	storetest.Exec(t, f.st, `DROP TRIGGER refuses ON com_nalet_katalog_items`)
	if err := os.Chmod(closed, 0o644); err != nil {
		t.Fatal(err)
	}
	aWhile(t, d)
	n := len(changes(t, f.st))
	if aWhile(t, d); len(changes(t, f.st)) != n || f.titlesOf(t, "films") != 1 {
		t.Errorf("without another file the scans are\n%s", scansOf(t, f.st))
	}
	writeTo(t, dir, "Spring (2019)/Spring (2019).mkv")
	until(t, "all taken in", func() bool { return f.titlesOf(t, "films") == 4 }, d)
}

// What such a scan could not read it hands on: some systems report the file again
// by themselves, others never.
func TestLC8AScanOfReportedPathsHandsOnWhatItCantRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	f, dir := watchedFilms(t, sintel)
	t.Cleanup(func() { f.s.Stop(10 * time.Second) })
	closed := filepath.Join(dir, "Tears of Steel (2012).mkv")
	if err := os.WriteFile(closed, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	job, _, err := f.st.StartScanOn(context.Background(), f.st.Pool(), "films", store.ScanOfChanges, model.ScanByWatch, f.s.runner)
	if err != nil {
		t.Fatal(err)
	}
	again := make(chan []string, 1)
	f.s.run(job, &scan{library: "films", by: model.ScanByWatch, paths: []string{filepath.Join(dir, sintel), closed}, again: func(paths []string) { again <- paths }})
	allEnd(t, f.st)
	select {
	case got := <-again:
		if len(got) != 1 || got[0] != closed {
			t.Errorf("handed on: %v", got)
		}
	default:
		t.Error("nothing is handed on")
	}
}

// An admin asks for a scan while one of reported paths runs, twice: that one is
// the answer, and one full scan follows it, by who asked first.
func TestLC8AScanAskedForDuringAScanOfPathsFollowsIt(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	d.drop() // what comes from now on is not reported
	writeTo(t, dir, bunny)
	h := hold(f.s)
	ctx := context.Background()
	job, _, err := f.st.StartScanOn(ctx, f.st.Pool(), "films", store.ScanOfChanges, model.ScanByWatch, f.s.runner)
	if err != nil {
		t.Fatal(err)
	}
	f.s.run(job, &scan{library: "films", by: model.ScanByWatch, paths: []string{filepath.Join(dir, sintel)}})
	h.wait(t)
	// Another instance is asked too, which looks once the full scan has ended.
	other := f.another()
	other.scheduleEvery = 700 * time.Millisecond
	t.Cleanup(func() { other.Stop(10 * time.Second) })
	for _, ask := range []struct {
		who string
		s   *Scanner
	}{{"dora", f.s}, {"ben", f.s}, {"dora", other}} {
		if got, err := ask.s.TriggerLibrary(ctx, "films", model.ScanByAdmin(ask.who)); err != nil || got != job {
			t.Errorf("%s is answered with %s, %v; want %s", ask.who, got, err, job)
		}
	}
	if !f.s.isAsked("films") {
		t.Error("nothing is asked for")
	}
	close(h.on)
	const doras = `SELECT count(*) FROM com_nalet_katalog_scanjobs WHERE startedby = 'dora'`
	for end := time.Now().Add(10 * time.Second); (storetest.Count(t, f.st, doras) == 0 || f.s.isAsked("films") || other.isAsked("films")) && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
	time.Sleep(50 * time.Millisecond)
	quiet(t, f.st)
	if got := scansOf(t, f.st); !strings.HasSuffix(got, "films watch (a file change) done\nfilms admin (dora) done") || f.titlesOf(t, "films") != 2 {
		t.Errorf("the scans are\n%s\nthe titles\n%s", got, f.titles(t))
	}
}

// While a full scan someone asked for waits, what is reported starts no scan of
// its own: that one comes first.
func TestLC8AScanAskedForComesBeforeWhatIsReported(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	f.s.asked.Store("films", true)
	writeTo(t, dir, bunny)
	if aWhile(t, d); len(changes(t, f.st)) != 0 {
		t.Errorf("before the one asked for:\n%s", scansOf(t, f.st))
	}
	f.s.asked.Delete("films")
	until(t, "taken in", listedIn(t, f.st, "added added media:/films/"+bunny), d)
}

// The last library is deleted: the default folder waits for the night, also when
// the service starts again, and is scanned as the libraries were. When each was
// scanned by hand alone nothing starts, and the library a scan someone asks for
// makes is scanned by hand alone too.
func TestLC8TheLastLibraryIsDeleted(t *testing.T) {
	for _, mode := range []string{"watch", "manual"} {
		t.Run(mode, func(t *testing.T) {
			f := newShare(t, storetest.Open(t))
			ctx := context.Background()
			f.write(t, sintel)
			for _, kind := range []string{"movies", "shows"} {
				if _, err := f.st.FirstLibrary(ctx, kind); err != nil {
					t.Fatal(err)
				}
			}
			setNight(t, f.st, 2*time.Hour)
			setSettle(t, f.st, "0")
			setMode(t, f.st, "movies", mode, 60)
			setMode(t, f.st, "shows", "manual", 60)
			for _, id := range []string{"movies", "shows"} {
				if _, err := f.st.DeleteLibrary(ctx, id, nil, "anna"); err != nil {
					t.Fatal(err)
				}
			}
			d := watchOf(t, f.s)
			watches := map[string]string{"watch": "on", "manual": ""}[mode]
			until(t, "looked at", func() bool { return d.leads && watchesOf(t, f.st) == watches }, d)
			aWhile(t, d)
			d.drop()
			until(t, "looked at again", func() bool { return d.leads && watchesOf(t, f.st) == watches }, d)
			if aWhile(t, d); scansOf(t, f.st) != "" {
				t.Fatalf("before the night the scans are\n%s", scansOf(t, f.st))
			}
			d.s.clock = func(now time.Time) time.Time { return now.Add(3 * time.Hour) }
			if mode == "manual" {
				if aWhile(t, d); scansOf(t, f.st) != "" {
					t.Fatalf("after the night the scans are\n%s", scansOf(t, f.st))
				}
				if _, err := f.s.Trigger(ctx, "nfs", model.ScanByAdmin("anna")); err != nil {
					t.Fatal(err)
				}
			}
			// Once the night's scan began the clock is right again: that scan ends
			// before the hour by a clock that is not.
			for end := time.Now().Add(10 * time.Second); scansOf(t, f.st) == "" && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
				d.look(ctx)
			}
			d.s.clock = func(now time.Time) time.Time { return now }
			until(t, "scanned", func() bool {
				return storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraries WHERE deletedat IS NULL AND kind = 'movies'`) == 1
			}, d)
			aWhile(t, d)
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_libraries WHERE deletedat IS NULL AND scanmode = $1`, mode); n != 1 {
				t.Errorf("the library that is made has another scan mode than %s", mode)
			}
			first := map[string]string{"watch": "- nightly (the nightly scan) done", "manual": "- admin (anna) done"}[mode]
			if got := scansOf(t, f.st); !strings.HasPrefix(got, first) || strings.Count(got, "\n- ") > 0 || mode == "manual" && strings.Contains(got, "(the") {
				t.Errorf("the scans are\n%s", got)
			}
		})
	}
}

// Folders that can't be watched: the library says why, is scanned in full an hour
// after the last short scan, and is watched, and scanned once, when they can be.
func TestLC8ALibraryThatCantBeWatchedSaysWhyAndIsScannedAtIntervals(t *testing.T) {
	const silent = "The storage of media:/films doesn't report changes. The library is scanned at intervals instead."
	for what, c := range map[string]struct {
		why  func(dir string) error
		note string
	}{
		"the folder is silent": {func(dir string) error { return &folderwatch.SilentError{Dir: dir} }, silent},
		"one below it is":      {func(dir string) error { return &folderwatch.SilentError{Dir: dir + "/below"} }, silent},
		"too many":             {func(string) error { return folderwatch.ErrTooMany }, watchTooMany},
	} {
		t.Run(what, func(t *testing.T) {
			f, dir := watchedFilms(t, sintel)
			var can atomic.Bool
			f.s.openWatch = func(ctx context.Context, dirs, skip []string, takes func(string) bool) (*folderwatch.Watch, error) {
				if !can.Load() {
					return nil, errors.Join(errors.New("the system says"), c.why(dir))
				}
				return folderwatch.Open(ctx, dirs, skip, takes)
			}
			f.s.watchAgain = 20 * time.Millisecond
			d := watchOf(t, f.s)
			const hourly = "films schedule (the schedule) done"
			until(t, "scanned as it can't be watched", func() bool {
				return watchesOf(t, f.st) == "films unavailable "+c.note && strings.Contains(scansOf(t, f.st), hourly)
			}, d)
			writeTo(t, dir, bunny)
			if aWhile(t, d); full(t, f.st) != 1 {
				t.Errorf("within the hour:\n%s", scansOf(t, f.st))
			}
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET startedat = startedat - interval '61 minutes', finishedat = finishedat - interval '61 minutes'`)
			until(t, "scanned an hour later", func() bool { return strings.Count(scansOf(t, f.st), hourly) == 2 && f.titlesOf(t, "films") == 2 }, d)
			can.Store(true)
			until(t, "watched", func() bool { return watchesOf(t, f.st) == "films on" }, d)
			writeTo(t, dir, steel)
			until(t, "scanned as files arrive", listedIn(t, f.st, "added added media:/films/"+steel), d)
		})
	}
}

// A real network share: what its server writes is not reported, and the library
// says so instead of believing that nothing happened.
func TestLC8ANetworkShareIsFoundOut(t *testing.T) {
	served, mounted := storetest.NetworkShare(t)
	st := storetest.Open(t)
	f := &legacy{st: st, root: mounted, s: New(st, config.Config{NFSRoot: mounted + "/media", Share: mounted}, processing.New(st.Pool()), nil)}
	addFolder(t, st, "films", "movies", "/films")
	writeTo(t, served, "films/"+sintel)
	setMode(t, st, "films", "watch", 60)
	setNight(t, st, 2*time.Hour)
	setSettle(t, st, "0")
	scannedBefore(t, st, "films", 20*time.Hour, "done")
	d := watchOf(t, f.s)
	until(t, "found out", func() bool {
		return watchesOf(t, st) == "films unavailable "+fmt.Sprintf(watchSilent, "media:/films") && f.titlesOf(t, "films") == 1
	}, d)
}

// A folder that is away marks nothing as gone, and the library says that it is
// not watched; when the folder is back it is, and is scanned in full once.
func TestLC8AFolderThatIsAwayMarksNothing(t *testing.T) {
	f, dir := watchedFilms(t, sintel, bunny)
	d := watchOf(t, f.s)
	begun(t, d)
	if err := os.Rename(dir, dir+"-away"); err != nil {
		t.Fatal(err)
	}
	until(t, "not watched", func() bool { return watchesOf(t, f.st) == "films unavailable "+watchAway }, d)
	if aWhile(t, d); missing(t, f.st, dir) != "" {
		t.Errorf("missing: %q", missing(t, f.st, dir))
	}
	// Another disk may be there meanwhile: an empty folder.
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	until(t, "watched", func() bool { return watchesOf(t, f.st) == "films on" }, d)
	if aWhile(t, d); missing(t, f.st, dir) != "" {
		t.Errorf("missing with an empty folder: %q", missing(t, f.st, dir))
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+"-away", dir); err != nil {
		t.Fatal(err)
	}
	writeTo(t, dir, steel)
	d.s.clock = func(now time.Time) time.Time { return now.Add(11 * time.Minute) }
	until(t, "read in full", func() bool { return f.titlesOf(t, "films") == 3 }, d)
	if missing(t, f.st, dir) != "" {
		t.Errorf("missing once it is back: %q", missing(t, f.st, dir))
	}
}

// Every path of a folder's is reported as it goes away; the folder is empty
// then, and none of its titles is gone.
func TestLC8AFolderEmptiedByItsDiskMarksNothing(t *testing.T) {
	f, dir := watchedFilms(t, sintel, bunny)
	d := watchOf(t, f.s)
	begun(t, d)
	for _, n := range []string{sintel, bunny} {
		if err := os.RemoveAll(filepath.Join(dir, filepath.Dir(n))); err != nil {
			t.Fatal(err)
		}
	}
	until(t, "looked at", listedIn(t, f.st, "passed folder-unavailable media:/films"), d)
	if missing(t, f.st, dir) != "" {
		t.Errorf("missing: %q", missing(t, f.st, dir))
	}
}

// A scan of reported paths asks the disk for no other file: with a great library
// each file that arrives would have all of it looked at.
func TestLC8AScanOfReportedPathsAsksForNoOther(t *testing.T) {
	f, dir := watchedFilms(t, sintel, bunny, steel)
	d := watchOf(t, f.s)
	begun(t, d)
	d.drop()
	for _, n := range []string{sintel, bunny} {
		if err := os.RemoveAll(filepath.Join(dir, filepath.Dir(n))); err != nil {
			t.Fatal(err)
		}
	}
	job, _, err := f.st.StartScanOn(context.Background(), f.st.Pool(), "films", store.ScanOfChanges, model.ScanByWatch, f.s.runner)
	if err != nil {
		t.Fatal(err)
	}
	f.s.run(job, &scan{library: "films", by: model.ScanByWatch, paths: []string{filepath.Join(dir, filepath.Dir(bunny))}})
	allEnd(t, f.st)
	if missing(t, f.st, dir) != bunny {
		t.Errorf("missing: %q", missing(t, f.st, dir))
	}
}

// One of two instances watches. When it is gone the other does, and reads the
// library in full, as nobody listened between; not at once, when that was only
// just done.
func TestLC8OneInstanceWatches(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	first, second := watchOf(t, f.s), watchOf(t, f.another())
	begun(t, first)
	writeTo(t, dir, bunny)
	until(t, "taken in", listedIn(t, f.st, bunny), first, second)
	aWhile(t, first, second)
	if n := len(changes(t, f.st)); n != 1 || second.watches != nil {
		t.Errorf("%d scans of changes, and the other watches: %v", n, second.watches != nil)
	}
	first.drop()
	writeTo(t, dir, steel)
	until(t, "watched by the other", func() bool { return second.leads && watchesOf(t, f.st) == "films on" }, second)
	if aWhile(t, second); full(t, f.st) != 1 {
		t.Errorf("read in full again at once:\n%s", scansOf(t, f.st))
	}
	second.s.clock = func(now time.Time) time.Time { return now.Add(11 * time.Minute) }
	until(t, "read in full by the other", func() bool { return strings.Count(scansOf(t, f.st), startup) == 2 && f.titlesOf(t, "films") == 3 }, second)
}

// The watches of an instance that is gone say nothing.
func TestLC8AWatchNobodyKeepsIsNotKnown(t *testing.T) {
	f, _ := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	is := func() *store.LibraryWatch {
		all, err := f.st.ScanTimes(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		return all.Of[0].Watch
	}
	if w := is(); w == nil || w.State != store.WatchOn {
		t.Errorf("while it is watched: %v", w)
	}
	if d.drop(); is() != nil || watchesOf(t, f.st) == "" {
		t.Errorf("once nobody watches: %v", is())
	}
}

// A library that is not watched by its mode is none that a file's arrival
// starts a scan of, also one that was watched; the libraries an update makes of
// an existing catalog are such.
func TestLC8OnlyALibraryThatIsWatchedIs(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	setMode(t, f.st, "films", "manual", 60)
	until(t, "watched no more", func() bool { return watchesOf(t, f.st) == "" }, d)
	before := scansOf(t, f.st)
	writeTo(t, dir, bunny)
	d.s.clock = func(now time.Time) time.Time { return now.Add(100 * time.Hour) }
	if aWhile(t, d); scansOf(t, f.st) != before {
		t.Errorf("the scans are\n%s", scansOf(t, f.st))
	}
}

func TestLC8AnUpdateOfAnExistingCatalogWatchesNothing(t *testing.T) {
	ctx := context.Background()
	st := storetest.OpenBeforeLibraries(t)
	f := newShare(t, st)
	film := f.write(t, sintel)
	storetest.AddItem(t, st, "film", "movie", "Sintel", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a', 'film', $1, true)`, film)
	d := watchOf(t, f.s)
	for _, step := range []func(context.Context) error{func(context.Context) error { return nil }, st.EnsureLibraries, st.EnsureLibraryScans, st.EnsureLibraryWatches} {
		if err := step(ctx); err != nil {
			t.Fatal(err)
		}
		f.write(t, bunny)
		aWhile(t, d)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_scanjobs`); n != 0 || watchesOf(t, st) != "" || !d.leads {
		t.Errorf("%d scans, the watches %q", n, watchesOf(t, st))
	}
}

// What is reported while a scan of the library runs waits for its end.
func TestLC8WhatArrivesDuringAScanWaits(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	d := watchOf(t, f.s)
	begun(t, d)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_scanjobs (id, source, status, startedat, heartbeatat, library_id, scope, trigger)
		VALUES ('runs', 'nfs', 'running', now(), now(), 'films', 'full', 'admin')`)
	writeTo(t, dir, bunny)
	for range 30 {
		d.look(context.Background())
		time.Sleep(10 * time.Millisecond)
	}
	if n := len(changes(t, f.st)); n != 0 {
		t.Errorf("%d scans beside the one that runs", n)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET status = 'done', finishedat = now() WHERE id = 'runs'`)
	until(t, "taken in", listedIn(t, f.st, "added added media:/films/"+bunny), d)
}

// On an install without a library the default folder is watched: a file that is
// copied into it makes the first library, which is watched then.
func TestLC8AFileOnAnInstallWithoutALibrary(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	if err := os.MkdirAll(f.root, 0o755); err != nil {
		t.Fatal(err)
	}
	setSettle(t, f.st, "0")
	d := watchOf(t, f.s)
	until(t, "watched", func() bool { return watchesOf(t, f.st) == "on" && scansOf(t, f.st) != "" }, d)
	f.write(t, sintel)
	until(t, "a title of the first library", func() bool { return f.titlesOf(t, "movies") == 1 && watchesOf(t, f.st) == "movies on" }, d)
	// The full scan after the watch began may be the one that meets it.
	f.write(t, bunny)
	until(t, "taken in", func() bool { return f.titlesOf(t, "movies") == 2 }, d)
}

// A first library leaves what arrives in another library's folder inside the
// default folder to that one.
func TestLC8EachLibraryScansWhatArrivesInItsOwnFolders(t *testing.T) {
	f := newShare(t, storetest.Open(t))
	f.write(t, sintel)
	if _, err := f.st.FirstLibrary(context.Background(), "movies"); err != nil {
		t.Fatal(err)
	}
	addFolder(t, f.st, "kids", "movies", "/media/kids")
	f.write(t, "kids/"+steel)
	setSettle(t, f.st, "0")
	d := watchOf(t, f.s)
	until(t, "watched", func() bool { return watchesOf(t, f.st) == "kids on\nmovies on" && full(t, f.st) >= 2 }, d)
	f.write(t, "kids/"+bunny)
	until(t, "taken in", func() bool { return f.titlesOf(t, "kids") == 2 }, d)
	if aWhile(t, d); f.titlesOf(t, "movies") != 1 || len(changes(t, f.st)) != 1 {
		t.Errorf("the titles are\n%s\nthe scans of changes %v", f.titles(t), changes(t, f.st))
	}
}

// With a pool of one connection the watch and its scans go on.
func TestLC8TheWatchNeedsNoSecondConnectionOfThePool(t *testing.T) {
	f, dir := watchedFilms(t, sintel)
	cfg, err := pgxpool.ParseConfig(f.st.Pool().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	one, err := store.New(context.Background(), cfg.ConnString()+map[bool]string{true: "&", false: "?"}[strings.Contains(cfg.ConnString(), "?")]+"pool_max_conns=1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(one.Close)
	d := watchOf(t, New(one, f.s.cfg, processing.New(one.Pool()), nil))
	begun(t, d)
	writeTo(t, dir, bunny)
	until(t, "taken in", listedIn(t, f.st, "added added media:/films/"+bunny), d)
}

// The migration on a catalog with rows, twice, and an instance of the version
// before it beside: that one starts what the schedule says, and watches nothing.
func TestLC8TheMigrationKeepsWhatIsThere(t *testing.T) {
	f, _ := films(t, sintel)
	setMode(t, f.st, "films", "watch", 60)
	storetest.Exec(t, f.st, `DROP TABLE com_nalet_katalog_librarywatches`)
	scannedBefore(t, f.st, "films", 20*time.Hour, "done")
	before := scansOf(t, f.st)
	// The function as 061 has it, applied again: 068 comes after it.
	of068 := func() bool {
		return storetest.Count(t, f.st, `SELECT count(*) FROM pg_proc WHERE oid = to_regproc('com_nalet_katalog_first_library') AND prosrc LIKE '%migration 068%'`) == 1
	}
	for range 2 { // the first time without the table, then with it
		storetest.Exec(t, f.st, migrations.Libraries)
		if of068() {
			t.Fatal("061 has 068's function")
		}
		for range 2 {
			if err := f.st.EnsureLibraryWatches(context.Background()); err != nil || !of068() {
				t.Fatalf("068's function is there: %v, %v", of068(), err)
			}
		}
	}
	if scansOf(t, f.st) != before || watchesOf(t, f.st) != "" {
		t.Errorf("the scans are\n%s\nthe watches\n%s", scansOf(t, f.st), watchesOf(t, f.st))
	}
	old := &schedule{s: f.s}
	old.s.zone = time.UTC
	t.Cleanup(func() { old.drop(); f.s.Stop(10 * time.Second) })
	storetest.Exec(t, f.st, `DROP TABLE com_nalet_katalog_librarywatches`)
	if old.look(context.Background()); !old.leads || old.watches != nil {
		t.Errorf("without the migration: leads %v, watches %v", old.leads, old.watches)
	}
	if _, _, err := f.st.StartScanOn(context.Background(), f.st.Pool(), "films", store.ScanOfChanges, model.ScanByWatch, "x"); err != nil {
		t.Error(err)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_scanjobs SET status = 'failed', finishedat = now() WHERE status = 'running'`)
}
