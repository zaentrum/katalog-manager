package itemactions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A series of both forms: "direct" and "retired" stand under it, "seasonal"
// and "seasonal retired" under its season; the original of a retired one is
// gone, its package the only copy. Another series has a season with an
// episode of its own.
const (
	rmSeason          = "50505050-0000-4000-8000-000000000010"
	rmDirect          = "a1a1a1a1-0000-4000-8000-000000000011"
	rmRetired         = "b2b2b2b2-0000-4000-8000-000000000012"
	rmSeasonal        = "c3c3c3c3-0000-4000-8000-000000000013"
	rmSeasonalRetired = "d4d4d4d4-0000-4000-8000-000000000014"
	rmOther           = "6e6e6e6e-0000-4000-8000-000000000015"
	rmOtherSeason     = "60606060-0000-4000-8000-000000000016"
	rmElsewhere       = "e5e5e5e5-0000-4000-8000-000000000017"
)

var rmEpisodes = []string{rmDirect, rmRetired, rmSeasonal, rmSeasonalRetired}

func rmIsRetired(id string) bool { return id == rmRetired || id == rmSeasonalRetired }

// removing is that catalog, in one of the library's layouts.
type removing struct {
	*v2Library
	layout string
	re     *runningReencoder
	bus    *removals
	// original and pkg are each episode's file ("" of a retired one) and
	// package folder.
	original, pkg map[string]string
}

// runningReencoder tells which items run. It calls before first each time it
// is asked: of every item once as the removal is checked, and of each once
// more as it is about to go. pid is the backend that asked.
type runningReencoder struct {
	fakeReencoder
	runs   map[string]string
	before func(id string)
	pid    int
	// gives is an error it answers of an item, nil for none.
	gives func(id string) error
}

func (r *runningReencoder) RunningIn(ctx context.Context, tx pgx.Tx, id string, _ bool) (string, error) {
	if r.before != nil {
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&r.pid); err != nil {
			return "", err
		}
		r.before(id)
	}
	if r.gives != nil {
		if err := r.gives(id); err != nil {
			return "", err
		}
	}
	return r.runs[id], nil
}

// asChecked runs do once as the removal checks the item id, asItGoes once as
// that item is about to go.
func (r *runningReencoder) asChecked(id string, do func()) { r.atThe(1, id, do) }
func (r *runningReencoder) asItGoes(id string, do func())  { r.atThe(2, id, do) }

func (r *runningReencoder) atThe(nth int, id string, do func()) {
	asked := 0
	r.before = func(of string) {
		if of == id {
			if asked++; asked == nth {
				do()
			}
		}
	}
}

// removals is a bus that notes the removals it is told of.
type removals struct {
	fakeBus
	ids []string
}

func (b *removals) EmitItem(_ context.Context, topic string, ev events.ItemEvent) {
	b.ids = append(b.ids, topic+" "+ev.Type+" "+ev.ItemID)
}

func newRemoving(t *testing.T, layout string) *removing {
	t.Helper()
	r := &removing{layout: layout, re: &runningReencoder{runs: map[string]string{}}, bus: &removals{},
		original: map[string]string{}, pkg: map[string]string{}}
	if layout == "v2" {
		r.v2Library = newV2Library(t)
	} else {
		st, dir := storetest.Open(t), t.TempDir()
		cfg := config.Config{NFSRoot: dir + "/media", PackagesRoot: dir + "/packages", LibraryRoot: dir + "/library"}
		r.v2Library = &v2Library{st: st, cfg: cfg, p: library.PathsOf(cfg), svc: New(st, cfg, processing.New(st.Pool()), nil)}
	}
	r.svc.events = r.bus
	r.svc.WithReencoder(r.re)
	storetest.AddItem(t, r.st, series, "series", "A Series", "")
	storetest.AddItem(t, r.st, rmSeason, "season", "Season 2", series)
	storetest.AddItem(t, r.st, rmOther, "series", "Another Series", "")
	storetest.AddItem(t, r.st, rmOtherSeason, "season", "Season 1", rmOther)
	for i, e := range []struct{ id, parent string }{{rmDirect, series}, {rmRetired, series}, {rmSeasonal, rmSeason},
		{rmSeasonalRetired, rmSeason}, {rmElsewhere, rmOtherSeason}} {
		r.episode(t, e.id, e.parent, rmIsRetired(e.id))
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = $2 WHERE id = $1`, e.id, i+1)
	}
	if layout == "v2" {
		librarytest.Write(t, filepath.Join(r.p.SeriesDir(series), library.ItemFile), []byte("{}\n"))
	}
	return r
}

// episode adds an episode with its file and its package; a retired one has
// its package alone.
func (r *removing) episode(t *testing.T, id, parent string, retired bool) {
	t.Helper()
	if r.layout == "v2" {
		r.original[id], r.pkg[id] = r.title(t, id, "episode", parent, true)
		if retired {
			r.retire(t, id)
			if err := os.Remove(r.original[id]); err != nil {
				t.Fatal(err)
			}
			r.original[id] = ""
		}
		return
	}
	storetest.AddItem(t, r.st, id, "episode", "Title "+id[:4], parent)
	r.pkg[id] = packageRoot(r.cfg.PackagesRoot, "episode", id)
	manifest := filepath.Join(r.pkg[id], "manifest.json")
	librarytest.Write(t, manifest, []byte("{}"))
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
		VALUES ('k-' || left($1::varchar, 8), $1::varchar, $2, false, 'packaged')`, id, manifest)
	if !retired {
		r.original[id] = filepath.Join(r.cfg.NFSRoot, "A Series", id+".mkv")
		librarytest.Write(t, r.original[id], []byte("an original"))
		file(t, r.st, id, r.original[id])
	}
}

func there(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// has reports whether the catalog holds the item.
func (r *removing) has(t *testing.T, id string) bool {
	t.Helper()
	return storetest.Count(t, r.st, `SELECT count(*) FROM com_nalet_katalog_items WHERE id = $1`, id) == 1
}

// untouched fails t when a row or a file of the items ids is gone.
func (r *removing) untouched(t *testing.T, what string, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if !r.has(t, id) {
			t.Errorf("%s: the row of %s is gone", what, id)
		}
		if p := r.original[id]; p != "" && !there(p) {
			t.Errorf("%s: the original of %s is gone", what, id)
		}
		if p := r.pkg[id]; p != "" && !there(p) {
			t.Errorf("%s: the package of %s is gone", what, id)
		}
	}
}

func both(t *testing.T, run func(t *testing.T, layout string)) {
	for _, layout := range []string{"legacy", "v2"} {
		t.Run(layout, func(t *testing.T) { run(t, layout) })
	}
}

// Removing a series takes every episode of it, under it or under a season,
// as each goes by itself: its rows always, its file with deleteFiles alone,
// its package with deletePackages alone, one that is the only copy too. The
// number of episodes the catalog said it has (Item.episodeCount) is the
// number that goes. Another series keeps all it has.
func TestRemovingASeriesTakesTheEpisodesUnderItsSeasons(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, tick := range []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
			t.Run(fmt.Sprintf("files %v, packages %v", tick.files, tick.packages), func(t *testing.T) {
				r := newRemoving(t, layout)
				ctx := context.Background()
				counts, err := r.st.EpisodeCounts(ctx, []string{series})
				if err != nil {
					t.Fatal(err)
				}
				res, err := r.svc.RemoveItem(ctx, series, tick.files, tick.packages, "")
				if err != nil || !res.Deleted || len(res.Errors) != 0 || len(res.Unlinked) != 0 {
					t.Fatalf("RemoveItem: %+v, %v", res, err)
				}
				if counts[series] != 4 || res.ItemsRemoved != counts[series]+2 {
					t.Errorf("%d items removed, and the catalog said %d episodes; want 4, its season and the series", res.ItemsRemoved, counts[series])
				}
				if want := map[bool]int32{true: 2}[tick.files]; res.FilesRemoved != want {
					t.Errorf("%d files removed, want %d", res.FilesRemoved, want)
				}
				wantPackages := map[bool]int32{true: 4}[tick.packages]
				if layout == "v2" && tick.packages {
					wantPackages++ // the series' own folder
				}
				if res.PackagesRemoved != wantPackages {
					t.Errorf("%d packages removed, want %d", res.PackagesRemoved, wantPackages)
				}
				for _, id := range append([]string{series, rmSeason}, rmEpisodes...) {
					if r.has(t, id) {
						t.Errorf("the row of %s stays", id)
					}
					if _, ok := storetest.Deleted(t, r.st, id); !ok {
						t.Errorf("%s is not in the deletion log", id)
					}
				}
				for _, id := range rmEpisodes {
					if p := r.original[id]; p != "" && there(p) == tick.files {
						t.Errorf("the original of %s is there: %v", id, there(p))
					}
					if there(r.pkg[id]) == tick.packages {
						t.Errorf("the package of %s is there: %v", id, there(r.pkg[id]))
					}
				}
				if layout == "v2" && there(r.p.SeriesDir(series)) == tick.packages {
					t.Errorf("the series' folder is there: %v", there(r.p.SeriesDir(series)))
				}
				r.untouched(t, "another series", rmOther, rmOtherSeason, rmElsewhere)
				if got := strings.Join(r.bus.ids, ", "); got != events.TopicRemoved+" series "+series {
					t.Errorf("told of %s, want the series' removal", got)
				}
			})
		}
	})
}

// A season removed by itself takes the episodes under it, and nothing of its
// series.
func TestRemovingASeasonTakesItsEpisodes(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		res, err := r.svc.RemoveItem(context.Background(), rmSeason, true, true, "")
		if err != nil || !res.Deleted || res.ItemsRemoved != 3 || res.FilesRemoved != 1 || res.PackagesRemoved != 2 || len(res.Errors) != 0 {
			t.Fatalf("RemoveItem: %+v, %v; want the season and its 2 episodes", res, err)
		}
		for _, id := range []string{rmSeason, rmSeasonal, rmSeasonalRetired} {
			if r.has(t, id) || (r.pkg[id] != "" && there(r.pkg[id])) || (r.original[id] != "" && there(r.original[id])) {
				t.Errorf("%s is not removed whole", id)
			}
		}
		r.untouched(t, "the series", series, rmDirect, rmRetired, rmOther, rmOtherSeason, rmElsewhere)
		if layout == "v2" && !there(filepath.Join(r.p.SeriesDir(series), library.ItemFile)) {
			t.Error("the series' record is gone")
		}
	})
}

// With the v2 layout and deletePackages alone, an original in its version's
// folder of an episode under a season goes back where it arrived before the
// folder goes.
func TestRemovingASeriesKeepsTheOriginalsOfTheEpisodesUnderItsSeasons(t *testing.T) {
	r := newRemoving(t, "v2")
	r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
	res, err := r.svc.RemoveItem(context.Background(), series, false, true, "")
	if err != nil || res.FilesRemoved != 0 || len(res.Errors) != 0 {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	if !there(r.original[rmSeasonal]) || there(r.p.SeriesDir(series)) {
		t.Errorf("the original is where it arrived: %v; the series' folder is there: %v", there(r.original[rmSeasonal]),
			there(r.p.SeriesDir(series)))
	}

	// Its place taken: its folder stays, and the series' with it.
	r = newRemoving(t, "v2")
	moved := r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
	librarytest.Write(t, r.original[rmSeasonal], []byte("another file"))
	res, err = r.svc.RemoveItem(context.Background(), series, false, true, "")
	if err != nil || !res.Deleted || !strings.Contains(strings.Join(res.Errors, "\n"), "is kept, a file lying where it arrived") {
		t.Fatalf("RemoveItem with the original's place taken: %+v, %v", res, err)
	}
	if !there(moved) {
		t.Error("the original whose place is taken is gone")
	}

	// A removal stopped after it says so too: the episode's row is gone.
	r = newRemoving(t, "v2")
	moved = r.inVersion(t, rmSeasonal, r.original[rmSeasonal], r.pkg[rmSeasonal])
	librarytest.Write(t, r.original[rmSeasonal], []byte("another file"))
	r.re.asChecked(series, func() { storetest.AddItem(t, r.st, "added", "episode", "Added", series) })
	_, err = r.svc.RemoveItem(context.Background(), series, false, true, "")
	if err == nil || !strings.Contains(err.Error(), "added meanwhile") || !strings.Contains(err.Error(), "the original "+moved+" is kept") {
		t.Errorf("RemoveItem stopped after an original was kept: %v", err)
	}
	if r.has(t, rmSeasonal) || !there(moved) {
		t.Errorf("the row is there: %v; the original is there: %v", r.has(t, rmSeasonal), there(moved))
	}
}

// An episode whose transcode, package or take-in runs, or whose original is
// being retired, refuses its removal, its season's and its series', named,
// and nothing is deleted. One held, waiting for its worker, or failed, does
// not.
func TestAnEpisodeInWorkRefusesTheWholeRemoval(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		ctx := context.Background()
		all := append([]string{series, rmSeason, rmOther, rmOtherSeason, rmElsewhere}, rmEpisodes...)
		refused := func(why, episode string, asked ...string) {
			t.Helper()
			for _, id := range asked {
				res, err := r.svc.RemoveItem(ctx, id, true, true, "")
				var busy *graph.ExtraRefused
				if !errors.As(err, &busy) || busy.Code != codeItemBusy || !strings.Contains(busy.Message, episode) ||
					!strings.Contains(busy.Message, why) || !strings.Contains(busy.Message, "A Series · S01E") || res.Deleted {
					t.Errorf("remove %s while %s: %+v, %v", id, why, res, err)
				}
				r.untouched(t, why, all...)
			}
			if len(r.bus.ids) != 0 {
				t.Errorf("told of %v", r.bus.ids)
			}
		}
		for _, step := range []string{"transcode", "package", "takein"} {
			r.re.runs = map[string]string{rmSeasonal: "its " + step + " is running"}
			refused("its "+step+" is running", rmSeasonal, series, rmSeason, rmSeasonal)
		}
		r.re.runs = map[string]string{rmDirect: "its package is running"}
		refused("its package is running", rmDirect, series, rmDirect)
		r.re.runs = nil

		// A service whose re-encoder cannot tell reads the steps itself.
		r.svc.WithReencoder(&fakeReencoder{})
		steps := processing.New(r.st.Pool())
		if err := steps.Upsert(ctx, rmSeasonal, "package", processing.StatusInProgress, nil, nil); err != nil {
			t.Fatal(err)
		}
		refused("its package is running", rmSeasonal, series, rmSeason, rmSeasonal)
		if err := steps.Upsert(ctx, rmSeasonal, "package", processing.StatusPending, nil, nil); err != nil {
			t.Fatal(err)
		}

		if layout == "v2" {
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring', retireeventid = 'ev-3',
				retireeventat = now() WHERE item_id = $1`, rmSeasonal)
			refused("its original is being retired", rmSeasonal, series, rmSeason, rmSeasonal)
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET state = 'present' WHERE item_id = $1`, rmSeasonal)
		}

		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = ANY($1)`, []string{series, rmSeasonal, rmDirect})
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 || res.FilesRemoved != 2 {
			t.Errorf("remove the series held, a package waiting: %+v, %v", res, err)
		}
	})
}

// A removal waits for whoever has an episode's lock, and checks what that one
// left: a retirement claimed meanwhile refuses it.
func TestARemovalChecksOnceItHasTheEpisodesLock(t *testing.T) {
	r := newRemoving(t, "v2")
	ctx := context.Background()
	tx, err := r.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := library.LockItem(ctx, tx, rmSeasonal); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring', retireeventid = 'ev-4', retireeventat = now()
		WHERE item_id = $1`, rmSeasonal); err != nil {
		t.Fatal(err)
	}
	answer := make(chan error, 1)
	go func() {
		_, err := r.svc.RemoveItem(ctx, series, true, true, "")
		answer <- err
	}()
	select {
	case err := <-answer:
		t.Fatalf("the removal did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-answer; err == nil || !strings.Contains(err.Error(), "its original is being retired") {
		t.Errorf("the removal, a retirement claimed meanwhile: %v", err)
	}
	r.untouched(t, "claimed meanwhile", append([]string{series, rmSeason}, rmEpisodes...)...)
}

// A series' folder stays while an item that keeps its row has a file in it:
// an episode left over with no parent, its package the only copy, or an item
// whose version lies there. The series and its episodes go.
func TestASeriesFolderStaysWithTheFilesOfAnItemThatIsKept(t *testing.T) {
	for name, keep := range map[string]func(t *testing.T, r *removing){
		"an episode left over": func(t *testing.T, r *removing) {
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET parent_id = 'a season that is gone' WHERE id = $1`, rmSeasonalRetired)
			// its folder's name alone says whose it is
			storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_itemversions WHERE item_id = $1`, rmSeasonalRetired)
		},
		"a version of another item": func(t *testing.T, r *removing) {
			to := filepath.Join(r.p.SeriesDir(series), "elsewhere")
			if err := os.Rename(r.pkg[rmElsewhere], to); err != nil {
				t.Fatal(err)
			}
			r.pkg[rmElsewhere] = to
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemversions SET dir = $2 WHERE item_id = $1`, rmElsewhere, to)
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRemoving(t, "v2")
			keep(t, r)
			kept, gone := rmSeasonalRetired, []string{rmDirect, rmRetired, rmSeasonal}
			if name != "an episode left over" {
				kept, gone = rmElsewhere, rmEpisodes
			}
			res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
			if err != nil || !res.Deleted || int(res.ItemsRemoved) != len(gone)+2 || len(res.Errors) != 1 ||
				!strings.Contains(res.Errors[0], "holds files of item "+kept+", which is kept") {
				t.Fatalf("RemoveItem: %+v, %v", res, err)
			}
			r.untouched(t, "kept", kept)
			for _, id := range gone {
				if r.has(t, id) || there(r.pkg[id]) {
					t.Errorf("%s stays", id)
				}
			}
		})
	}
}

// A file that cannot be deleted stops the removal: the episodes before it are
// gone with their files, the one it is of and those after it keep their rows
// and their files, and so do the season and the series. Asked again once it
// can be, the removal finishes.
func TestARemovalStoppedOnTheWayIsFinishedByAskingAgain(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		ctx := context.Background()
		// A folder with a file in it, in the original's place, is no file to
		// delete.
		stuck := r.original[rmSeasonal]
		if err := os.Remove(stuck); err != nil {
			t.Fatal(err)
		}
		librarytest.Write(t, filepath.Join(stuck, "in the way"), []byte("x"))
		_, err := r.svc.RemoveItem(ctx, series, true, true, "")
		var stopped *graph.ExtraRefused
		if !errors.As(err, &stopped) || stopped.Code != codeRemovalUnfinished ||
			!strings.HasPrefix(stopped.Message, "2 of 6 items were removed; stopped at A Series · S01E03") ||
			!strings.Contains(stopped.Message, rmSeasonal) {
			t.Fatalf("RemoveItem: %v", err)
		}
		for _, id := range []string{rmDirect, rmRetired} {
			if r.has(t, id) || there(r.pkg[id]) {
				t.Errorf("%s, removed before the stop, stays", id)
			}
			if _, ok := storetest.Deleted(t, r.st, id); !ok {
				t.Errorf("%s is not in the deletion log", id)
			}
		}
		r.untouched(t, "after the stop", series, rmSeason, rmSeasonal, rmSeasonalRetired)
		if _, ok := storetest.Deleted(t, r.st, rmSeasonal); ok {
			t.Error("the episode it stopped at is in the deletion log")
		}
		if got, want := strings.Join(r.bus.ids, ", "), events.TopicRemoved+" episode "+rmDirect+", "+events.TopicRemoved+" episode "+rmRetired; got != want {
			t.Errorf("told of %s, want %s", got, want)
		}

		if err := os.Remove(filepath.Join(stuck, "in the way")); err != nil {
			t.Fatal(err)
		}
		res, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if err != nil || !res.Deleted || res.ItemsRemoved != 4 || len(res.Errors) != 0 {
			t.Fatalf("RemoveItem again: %+v, %v", res, err)
		}
		for _, id := range append([]string{series, rmSeason}, rmEpisodes...) {
			if r.has(t, id) || (r.pkg[id] != "" && there(r.pkg[id])) {
				t.Errorf("%s stays", id)
			}
		}
	})
}

// A removal whose rows cannot be committed once the files are gone says so,
// and leaves every row: asked again, it finishes.
func TestARemovalNotCommittedIsFinishedByAskingAgain(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		ctx := context.Background()
		storetest.Exec(t, r.st, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE 'no commit'; END $$`)
		storetest.Exec(t, r.st, `CREATE CONSTRAINT TRIGGER refuse AFTER DELETE ON com_nalet_katalog_items
			DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse()`)
		res, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if err == nil || res.Deleted || !strings.Contains(err.Error(), "remove it again") {
			t.Fatalf("RemoveItem: %+v, %v", res, err)
		}
		all := append([]string{series, rmSeason}, rmEpisodes...)
		for _, id := range all {
			if !r.has(t, id) {
				t.Errorf("the row of %s is gone", id)
			}
		}
		if len(r.bus.ids) != 0 {
			t.Errorf("told of %v", r.bus.ids)
		}
		storetest.Exec(t, r.st, `DROP TRIGGER refuse ON com_nalet_katalog_items`)
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 6 || len(res.Errors) != 0 {
			t.Fatalf("RemoveItem again: %+v, %v", res, err)
		}
		for _, id := range all {
			if r.has(t, id) || (r.original[id] != "" && there(r.original[id])) || (r.pkg[id] != "" && there(r.pkg[id])) {
				t.Errorf("%s stays", id)
			}
		}
	})
}

// An episode added to a season while the series is removed keeps its row and
// its file, and so do its season and its series, which the removal says; asked
// again, it goes too.
func TestAnEpisodeAddedWhileItsSeriesIsRemovedIsKept(t *testing.T) {
	const added = "f7f7f7f7-0000-4000-8000-000000000018"
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		ctx := context.Background()
		r.re.asChecked(series, func() { r.episode(t, added, rmSeason, false) }) // the last one checked
		_, err := r.svc.RemoveItem(ctx, series, true, true, "")
		r.re.before = nil
		if err == nil || !strings.Contains(err.Error(), "4 of 6 items were removed; stopped at") ||
			!strings.Contains(err.Error(), "added meanwhile: item "+added) {
			t.Fatalf("RemoveItem: %v", err)
		}
		r.untouched(t, "added meanwhile", series, rmSeason, added)
		for _, id := range rmEpisodes {
			if r.has(t, id) {
				t.Errorf("the row of %s stays", id)
			}
		}
		if res, err := r.svc.RemoveItem(ctx, series, true, true, ""); err != nil || res.ItemsRemoved != 3 {
			t.Fatalf("RemoveItem again: %+v, %v", res, err)
		}
		if r.has(t, added) || there(r.original[added]) || there(r.pkg[added]) {
			t.Error("the episode added is not removed whole")
		}
	})
}

// One added as the rows are committed keeps its row, and the answer names it.
func TestAnEpisodeAddedAsItsSeriesGoesIsNamed(t *testing.T) {
	r := newRemoving(t, "legacy")
	storetest.Exec(t, r.st, `CREATE FUNCTION add_one() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		INSERT INTO com_nalet_katalog_items (id, type, title, parent_id) VALUES ('late', 'episode', 'Late', OLD.id);
		RETURN NULL; END $$`)
	storetest.Exec(t, r.st, `CREATE CONSTRAINT TRIGGER add_one AFTER DELETE ON com_nalet_katalog_items
		DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (OLD.type = 'series') EXECUTE FUNCTION add_one()`)
	res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
	if err != nil || !res.Deleted || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], "and kept: item late") {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	if !r.has(t, "late") {
		t.Error("the episode added is gone")
	}
}

// A catalog that cannot record the deletion, or whose layout cannot be read,
// deletes no file.
func TestARemovalTheCatalogCannotDoDeletesNoFile(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, broken := range []string{"com_nalet_katalog_deleteditems", "com_nalet_katalog_settings"} {
			r := newRemoving(t, layout)
			storetest.Exec(t, r.st, `ALTER TABLE `+broken+` RENAME TO away`)
			if res, err := r.svc.RemoveItem(context.Background(), series, true, true, ""); err == nil || res.Deleted {
				t.Fatalf("RemoveItem without %s: %+v, %v", broken, res, err)
			}
			r.untouched(t, "without "+broken, append([]string{series, rmSeason}, rmEpisodes...)...)
		}
	})
}
