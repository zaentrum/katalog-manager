package rest

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// scans has a scan take the files of f too.
func (f *keeping) scans(t *testing.T) *scanning {
	t.Helper()
	s := scanner.New(f.st, f.cfg, processing.New(f.st.Pool()), nil)
	t.Cleanup(func() { s.Stop(10 * time.Second) })
	return &scanning{ingester: f.ingester, s: s}
}

// takes has the addon ask for a place for a new file of size bytes, before it
// brings it.
func (f *keeping) takes(t *testing.T, kind string, size int64) {
	t.Helper()
	p, err := storageops.New(f.st, f.cfg).TakePlace(context.Background(),
		storageops.Wanted{Kind: kind, Use: storageops.UseNew, Bytes: size, Promise: true, By: "addon-1"})
	if err != nil || p.ID == "" {
		t.Fatalf("the place is %+v, %v", p, err)
	}
}

// places are the places promised: whose, for what, and how much.
func (f *keeping) places(t *testing.T) string {
	t.Helper()
	return f.text(t, `SELECT COALESCE(string_agg(concat_ws(' ', COALESCE(i.title, '-'), COALESCE(p.askedfor, 'its steps'), p.bytes), ', '
			ORDER BY i.title, p.askedfor), '')
		FROM com_nalet_katalog_storageplaces p LEFT JOIN com_nalet_katalog_items i ON i.id = p.item_id`)
}

// The place an addon asked for is the title's once its file is handed over: from
// there on it is for what the title's steps need.
func TestL_C22_AFileHandedOverHoldsThePlaceAskedForIt(t *testing.T) {
	f := newKeeping(t)
	f.takes(t, "movie", 100)
	if got := f.places(t); got != "- new 300" {
		t.Fatalf("promised is %s", got)
	}
	path := f.arrival(t, f.two.Media, "Big Buck Bunny.mkv", string(make([]byte, 100)))
	if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	if got := f.places(t); got != "Big Buck Bunny its steps 200" {
		t.Errorf("promised is %s, want the title's", got)
	}
}

// A scan may take a file before it is handed over. The hand-over, answered with
// the title there is, uses the place up all the same, and once alone.
func TestL_C22_AFileAScanTookFirstHoldsThePlaceAskedForIt(t *testing.T) {
	for name, body := range map[string]map[string]any{
		"a film":            {"type": "movie", "title": "Big Buck Bunny"},
		"a film by its ids": {"type": "movie", "title": "Big Buck Bunny", "identity": map[string]any{"tmdb": "10378"}},
		"an episode":        episodeBody("", "Big Buck Bunny", map[string]any{"tmdb": "1"}, 1, 1),
	} {
		t.Run(name, func(t *testing.T) {
			f := newKeeping(t)
			kind, rel := "movie", "Big Buck Bunny (2008).mkv"
			if body["type"] == "episode" {
				kind, rel = "episode", "Big Buck Bunny/Big Buck Bunny S01E01.mkv"
			}
			f.takes(t, kind, 100)
			body["path"] = f.arrival(t, f.two.Media, rel, string(make([]byte, 100)))
			f.scans(t).scan(t)
			if got := f.places(t); got != "- new 300" {
				t.Fatalf("after the scan promised is %s", got)
			}
			hand := func(what, want string) {
				t.Helper()
				if code, answer := f.ingest(t, body); code != http.StatusOK || answer["created"] != false {
					t.Fatalf("%s: %d %v", what, code, answer)
				}
				if got := f.text(t, `SELECT string_agg(concat_ws(' ', item_id IS NOT NULL, COALESCE(askedfor, 'its steps'), bytes), ', ' ORDER BY bytes)
					FROM com_nalet_katalog_storageplaces`); got != want {
					t.Errorf("%s: promised is %s, want %s", what, got, want)
				}
			}
			hand("handed over", "t its steps 200")
			// Another file of that size is under way: its place is its own.
			f.takes(t, kind, 100)
			hand("handed over again", "t its steps 200, f new 300")
			// What its steps asked for before stays while no place was asked for the
			// file, and gives way to one that was.
			storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_storageplaces WHERE item_id IS NULL`)
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_storageplaces SET askedby = 'katalog-manager', bytes = 199`)
			hand("handed over without a place", "t its steps 199")
			f.takes(t, kind, 100)
			hand("handed over after its steps asked", "t its steps 200")
			// A title whose package is whole needs nothing more.
			storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_storageplaces`)
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, item_id, step, status)
				SELECT 'p', now(), item_id, 'package', 'done' FROM com_nalet_katalog_playbackassets LIMIT 1`)
			f.takes(t, kind, 99)
			f.takes(t, kind, 100)
			hand("handed over once it is whole", "f new 297")
		})
	}
}

// A series made as an episode is taken over by a hand-over is kept with the
// episode, whose file is all it has.
func TestL_C21_ASeriesMadeInATakeOverIsKeptWithItsEpisode(t *testing.T) {
	f := newKeeping(t)
	was := f.arrival(t, f.two.Media, "Pioneer One/Pioneer One S01E01.mkv", "an episode")
	f.scans(t).scan(t)
	// Both lie on the further storage, and the series is another one, says a person.
	path := f.arrival(t, f.two.Fast, "Pioneer One/Pioneer One S01E01.mkv", "an episode")
	if err := os.RemoveAll(filepath.Dir(was)); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_playbackassets SET path = $1`, path)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = $1`, path)
	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE type = 'episode'`, storagetest.FastID)
	f.matched(t, f.text(t, `SELECT id FROM com_nalet_katalog_items WHERE type = 'series'`), "person", "tmdb", "99")
	code, answer := f.ingest(t, episodeBody(path, "Another", map[string]any{"tmdb": "1"}, 1, 1))
	if code != http.StatusOK || answer["created"] != false {
		t.Fatalf("%d %v", code, answer)
	}
	id, _ := answer["seriesId"].(string)
	if got := f.text(t, `SELECT concat_ws(' ', title, (SELECT name FROM com_nalet_katalog_storages WHERE id = storage_id))
		FROM com_nalet_katalog_items WHERE id = $1`, id); got != "Another fast" {
		t.Errorf("the series made is %q, want it on the episode's storage; %v", got, answer)
	}
}

// A step its worker began before it asked for the title waits as one that was
// not begun: it is pending, and neither its silence nor its start counts.
func TestL_C22_AStepBegunWithoutRoomIsPendingAgain(t *testing.T) {
	f := newKeeping(t)
	path := f.arrival(t, f.two.Fast, "Big Buck Bunny.mkv", "the original")
	if code, answer := f.ingest(t, map[string]any{"path": path, "type": "movie", "title": "Big Buck Bunny"}); code != http.StatusOK {
		t.Fatalf("%d %v", code, answer)
	}
	id := f.titleOf(t, path)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemprocessingsteps`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step, status, attempts, startedat)
		VALUES ('c', localtimestamp, localtimestamp, $1, 'chapter', 'done', 1, NULL),
			('t', localtimestamp, localtimestamp, $1, 'transcode', 'in_progress', 3, localtimestamp - interval '1 day')`, id)
	step := func() string {
		t.Helper()
		return f.text(t, `SELECT concat_ws(' ', status, attempts, failures, startedat IS NOT NULL, COALESCE(details, '-'))
			FROM com_nalet_katalog_itemprocessingsteps WHERE step = 'transcode'`)
	}
	f.two.Room(f.two.Fast, 1000*storagetest.GB, 0)
	for range 2 { // asked again it is the same
		if w := do(f.h, http.MethodGet, "/api/analyze/items/"+id, "", f.svc); w.Code != http.StatusServiceUnavailable {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if got := step(); got != "pending 2 0 f waits_for=no-room" {
			t.Errorf("the step is %s", got)
		}
	}
	if err := processing.New(f.st.Pool()).Upsert(context.Background(), id, "transcode", processing.StatusInProgress, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got := step(); got != "in_progress 3 0 t -" {
		t.Errorf("begun again the step is %s", got)
	}
}
