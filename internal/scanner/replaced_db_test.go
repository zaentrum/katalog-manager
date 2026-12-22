package scanner

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// analyzed gives the one title the catalog holds what the pipeline read of it,
// and answers it as it stands: its marks, chapters and steps.
func analyzed(t *testing.T, st *store.Store) func() string {
	t.Helper()
	var id string
	if err := st.Pool().QueryRow(context.Background(), `SELECT id FROM com_nalet_katalog_items`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_mediasegments (id, item_id, kind, startms, endms, source)
		VALUES ('m-credits', $1, 'credits', 500000, 590000, 'blackframe')`, id)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemchapters (id, item_id, startms, endms, title, ordinal)
		VALUES ('c-1', $1, 0, 1000, 'Opening', 1)`, id)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status)
		SELECT 'st-' || s, $1, s, 'done' FROM unnest(ARRAY['chapter', 'blackframe', 'transcode', 'package']) s`, id)
	stands := func() string {
		var s string
		if err := st.Pool().QueryRow(context.Background(), `SELECT concat_ws(E'\n',
				(SELECT string_agg(m::text, '|' ORDER BY m.id) FROM com_nalet_katalog_mediasegments m),
				(SELECT string_agg(c::text, '|' ORDER BY c.id) FROM com_nalet_katalog_itemchapters c),
				(SELECT string_agg(p::text, '|' ORDER BY p.step) FROM com_nalet_katalog_itemprocessingsteps p WHERE p.step <> 'scan'),
				(SELECT count(*) FROM com_nalet_katalog_items)::text)`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	return stands
}

// No scan starts anything of a title whose file it knows: one that was only
// touched, restored with another time, written again with what it held, or
// found by two scans at once keeps its marks, chapters and steps. Only a
// replace (replaceSource) has a title read again.
func TestNoScanStartsATitleAgain(t *testing.T) {
	f := newV2(t)
	// the legacy layout: the media root alone, a title known by its path
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_settings`)
	file := f.write(t, "media/Sintel (2010).mkv", 3000, 's')
	f.scan(t)
	stands := analyzed(t, f.st)
	want := stands()

	for what, change := range map[string]func(){
		"touched": func() {
			later := time.Now().Add(72 * time.Hour)
			if err := os.Chtimes(file, later, later); err != nil {
				t.Fatal(err)
			}
		},
		"restored with an old time": func() {
			f.write(t, "media/Sintel (2010).mkv", 3000, 's')
			old := time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC)
			if err := os.Chtimes(file, old, old); err != nil {
				t.Fatal(err)
			}
		},
		"two scans at once": func() {
			var wg sync.WaitGroup
			for range 2 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := f.s.walk(context.Background(), func() {}); err != nil {
						t.Error(err)
					}
				}()
			}
			wg.Wait()
		},
	} {
		change()
		if res := f.scan(t); res.itemsInserted != 0 {
			t.Errorf("%s: the scan made %d titles", what, res.itemsInserted)
		}
		if got := stands(); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", what, got, want)
		}
	}
}

// With the library's v2 layout a file renamed or moved, as a storage move
// does, takes its title along by its size and quick hash, and a title whose
// original was retired lives as its package: neither is read again, also when
// the retired original arrives once more.
func TestAMovedOrRetiredOriginalStartsNothing(t *testing.T) {
	f := newV2(t)
	file := f.write(t, ".work/incoming/Sintel (2010).mkv", 3000, 's')
	f.scan(t)
	stands := analyzed(t, f.st)
	want := stands()

	moved := filepath.Join(f.cfg.ArrivalsRoot, "moved", "Sintel.mkv")
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(file, moved); err != nil {
		t.Fatal(err)
	}
	if res := f.scan(t); res.itemsInserted != 0 {
		t.Errorf("moved: the scan made %d titles", res.itemsInserted)
	}
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_playbackassets WHERE path = $1`, moved); n != 1 {
		t.Error("the title did not follow its file")
	}
	if got := stands(); got != want {
		t.Errorf("moved:\n%s\nwant\n%s", got, want)
	}

	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets`)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL, deletedat = now()`)
	if err := os.Remove(moved); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	f.write(t, ".work/incoming/Sintel (2010).mkv", 3000, 's')
	if res := f.scan(t); res.itemsInserted != 0 {
		t.Errorf("a retired original arriving again made %d titles", res.itemsInserted)
	}
	if got := stands(); got != want {
		t.Errorf("retired:\n%s\nwant\n%s", got, want)
	}
}
