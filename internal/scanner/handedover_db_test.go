package scanner

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// whileWritten scans while another transaction has written sql (args) and not
// committed it: the scan reads what was before it, waits for it, and goes on
// once it is committed.
func (f *legacy) whileWritten(t *testing.T, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	scanned := make(chan error, 1)
	go func() {
		_, err := f.s.walk(ctx, func() {})
		scanned <- err
	}()
	// The scan waits for a row the transaction wrote. Others may wait for the
	// transaction to end too: an index another test builds CONCURRENTLY waits out
	// every transaction that had a snapshot when it looked, and is no sign of the
	// scan.
	for end := time.Now().Add(20 * time.Second); storetest.Count(t, f.st,
		`SELECT count(*) FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid))
			AND wait_event IN ('transactionid', 'tuple')`, pid) == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the scan waits for nothing")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-scanned; err != nil {
		t.Fatal(err)
	}
}

// An episode a scan makes goes into no series that was removed since the scan
// found it, as a hand-over removes one it emptied: the scan makes the series
// again.
func TestAScanPutsNoEpisodeIntoASeriesRemovedMeanwhile(t *testing.T) {
	f := newLegacy(t, storetest.Open(t))
	first := f.write(t, "series/Show/Show.S01E01.mkv")
	f.scan(t)
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	f.write(t, "series/Show/Show.S01E02.mkv")
	f.whileWritten(t, `WITH assets AS (DELETE FROM com_nalet_katalog_playbackassets)
		DELETE FROM com_nalet_katalog_items`)
	if got, want := f.episodes(t), "S01E02 Show.S01E02.mkv -"; got != want {
		t.Errorf("the episodes are %q, want %q", got, want)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items e JOIN com_nalet_katalog_items s ON s.id = e.parent_id
		WHERE e.type = 'episode' AND s.type = 'series'`); n != 1 {
		t.Errorf("%d episodes in a series there is, want one", n)
	}
}

// The episodes a file's name numbers are linked to its episode only while that is
// where the scan met it: one a hand-over moves meanwhile covers what the hand-over
// says.
func TestAScanLinksNothingToAnEpisodeMovedMeanwhile(t *testing.T) {
	for name, before := range map[string]string{
		"an episode to make": `DELETE FROM com_nalet_katalog_items WHERE episodenumber = 2`,
		"an episode to link": `UPDATE com_nalet_katalog_items SET coveredby = NULL WHERE episodenumber = 2`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newLegacy(t, storetest.Open(t))
			f.write(t, "series/Show/Show.S01E01E02.mkv")
			f.scan(t)
			storetest.Exec(t, f.st, before)
			f.whileWritten(t, `UPDATE com_nalet_katalog_items SET episodenumber = 5, handedover = true, namedby = 'handover' WHERE episodenumber = 1`)
			if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE coveredby IS NOT NULL`); n != 0 {
				t.Errorf("%d episodes are covered, want none: %s", n, f.episodes(t))
			}
			made := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'episode'`)
			if want := map[string]int{"an episode to make": 1, "an episode to link": 2}[name]; made != want {
				t.Errorf("%d episodes, want %d: %s", made, want, f.episodes(t))
			}
		})
	}
}
