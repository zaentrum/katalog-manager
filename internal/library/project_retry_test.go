package library

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// retryCatalog is the projection's fixture with every title recorded, none
// projected yet, the layout v2 and the projector's clock the test's: pass
// runs one pass and answers how many titles and people it projected, later
// moves the clock past the moment a title held back is tried again.
type retryCatalog struct {
	st    *store.Store
	p     *Projector
	paths Paths
	at    time.Time
}

func newRetryCatalog(t *testing.T) *retryCatalog {
	t.Helper()
	st := storetest.Open(t)
	fillProjection(t, st)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	root := filepath.Join(t.TempDir(), "library")
	cfg := config.Config{LibraryRoot: root, WorkRoot: root + "/.work"}
	c := &retryCatalog{st: st, paths: PathsOf(cfg), at: time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)}
	for _, id := range []string{fxFilm, fxPlain, fxSeries, fxEp1, fxEp2, fxEp3} {
		if _, err := c.paths.EnsureItemRecord(context.Background(), st.Pool(), id); err != nil {
			t.Fatal(err)
		}
	}
	c.p = NewProjector(st.Pool(), cfg)
	c.p.now = func() time.Time { return c.at }
	return c
}

func (c *retryCatalog) pass(t *testing.T) (items, people int, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return c.p.Pass(ctx)
}

func (c *retryCatalog) later() { c.at = c.at.Add(time.Hour) }

// behind reports whether the catalog still marks the title id behind.
func (c *retryCatalog) behind(t *testing.T, id string) bool {
	t.Helper()
	return storetest.Count(t, c.st, `SELECT count(*) FROM com_nalet_katalog_items
		WHERE id = $1 AND (libraryprojectedat IS NULL OR modifiedat > libraryprojectedat)`, id) == 1
}

func (c *retryCatalog) change(t *testing.T, id string) {
	t.Helper()
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_items SET modifiedat = COALESCE(modifiedat, '2026-09-04') + interval '1 minute'
		WHERE id = $1`, id)
}

func moveTo(t *testing.T, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

// The library's folder away for a pass, a title changed meanwhile: the pass
// says so and makes nothing in the folder's place, and the next pass after it
// is back writes the change, in the same process and without waiting.
func TestATitleIsProjectedAgainAfterTheLibraryWasAway(t *testing.T) {
	c := newRetryCatalog(t)
	if items, people, err := c.pass(t); err != nil || items != 6 || people != 3 {
		t.Fatalf("the first pass: %d items, %d people, %v; want 6 and 3", items, people, err)
	}
	away := c.paths.Root + ".away"
	moveTo(t, c.paths.Root, away)
	passAway := func(behind string) {
		t.Helper()
		if items, people, err := c.pass(t); err == nil || items+people != 0 {
			t.Errorf("%s behind, the library away: %d items, %d people, %v; want an error and nothing", behind, items, people, err)
		}
		if _, err := os.Stat(c.paths.Root); !os.IsNotExist(err) {
			t.Errorf("%s behind: something was made where the library was: %v", behind, err)
		}
	}
	// A person alone behind: no title is looked at.
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_people SET libraryprojectedat = NULL WHERE id = $1`, fxBen)
	passAway("a person")
	c.change(t, fxFilm)
	passAway("a title")
	moveTo(t, away, c.paths.Root)
	if items, people, err := c.pass(t); err != nil || items != 1 || people != 1 || c.behind(t, fxFilm) {
		t.Errorf("a pass with the library back: %d items, %d people, %v; the film behind: %v", items, people, err, c.behind(t, fxFilm))
	}
}

// A title whose item.json is not there, its library's folder there, is left
// alone and tried again later: the file back, a pass then projects it,
// without a restart.
func TestATitleWithoutItsItemJSONIsTriedAgain(t *testing.T) {
	c := newRetryCatalog(t)
	item := filepath.Join(c.paths.MovieDir(fxFilm), ItemFile)
	moveTo(t, item, item+".away")
	if items, people, err := c.pass(t); err != nil || items != 5 || people != 3 {
		t.Fatalf("the first pass: %d items, %d people, %v; want 5 and 3", items, people, err)
	}
	moveTo(t, item+".away", item)
	if items, _, err := c.pass(t); err != nil || items != 0 {
		t.Errorf("a pass right after: %d items, %v; want the title left for later", items, err)
	}
	c.later()
	if items, _, err := c.pass(t); err != nil || items != 1 || c.behind(t, fxFilm) {
		t.Errorf("a later pass: %d items, %v; want the film", items, err)
	}
}

// A title whose projection fails every time, first in line, ends the pass
// neither for the titles after it nor for people; it stays behind, and is
// written once what was wrong is gone.
func TestATitleThatCannotBeProjectedDoesNotEndThePass(t *testing.T) {
	c := newRetryCatalog(t)
	storetest.Exec(t, c.st, `UPDATE com_nalet_katalog_items SET modifiedat = '2000-01-01' WHERE id = $1`, fxFilm)
	// metadata.json is a folder: no file can be renamed over it.
	md := filepath.Join(c.paths.MovieDir(fxFilm), "metadata.json")
	if err := os.MkdirAll(filepath.Join(md, "in-the-way"), 0o755); err != nil {
		t.Fatal(err)
	}
	if items, people, err := c.pass(t); err != nil || items != 5 || people != 3 {
		t.Errorf("the first pass: %d items, %d people, %v; want the five others and 3 people", items, people, err)
	}
	for range 2 {
		c.later()
		if items, _, err := c.pass(t); err != nil || items != 0 || !c.behind(t, fxFilm) {
			t.Errorf("a later pass: %d items, %v; the film behind: %v", items, err, c.behind(t, fxFilm))
		}
	}
	if err := os.RemoveAll(md); err != nil {
		t.Fatal(err)
	}
	c.later()
	if items, _, err := c.pass(t); err != nil || items != 1 || c.behind(t, fxFilm) {
		t.Errorf("a pass with the way clear: %d items, %v; want the film", items, err)
	}
}

// A title is missing only when its item.json does not exist and the library's
// folder is there: with the folder away, or the title's folder unreadable,
// ProjectItem answers an error, not that there is no record.
func TestATitleIsMissingOnlyWhenItsFileIsNotThere(t *testing.T) {
	c := newRetryCatalog(t)
	ctx := context.Background()
	away := c.paths.Root + ".away"
	moveTo(t, c.paths.Root, away)
	if ok, err := c.p.ProjectItem(ctx, fxFilm); ok || err == nil {
		t.Errorf("the library away: %v, %v; want an error", ok, err)
	}
	moveTo(t, away, c.paths.Root)
	// The title's folder is a file: its item.json cannot be looked at.
	dir := c.paths.MovieDir(fxFilm)
	moveTo(t, dir, dir+".away")
	if err := os.WriteFile(dir, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.p.ProjectItem(ctx, fxFilm); ok || err == nil {
		t.Errorf("the title's folder unreadable: %v, %v; want an error", ok, err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	// Not there, the library's folder there: no record.
	if ok, err := c.p.ProjectItem(ctx, fxFilm); ok || err != nil {
		t.Errorf("no item.json: %v, %v; want no record and no error", ok, err)
	}
}

// The library's folder gone in the middle of a pass ends the pass, and no
// title is held back for it: the next pass with the folder back projects the
// rest, without waiting.
func TestALibraryThatGoesDuringAPassHoldsNoTitleBack(t *testing.T) {
	c := newRetryCatalog(t)
	away := c.paths.Root + ".away"
	// The clock is read once at the start of the titles, then once for each
	// projection: the folder goes as the second title is projected.
	calls := 0
	c.p.now = func() time.Time {
		if calls++; calls == 3 {
			moveTo(t, c.paths.Root, away)
		}
		return c.at
	}
	if items, people, err := c.pass(t); err == nil || items != 1 || people != 0 {
		t.Fatalf("the pass the library left in: %d items, %d people, %v; want 1 and an error", items, people, err)
	}
	moveTo(t, away, c.paths.Root)
	if items, people, err := c.pass(t); err != nil || items != 5 || people != 3 {
		t.Errorf("the next pass: %d items, %d people, %v; want the other 5 and 3 people", items, people, err)
	}
}

// A pass ends though more titles than it reads at once cannot be projected:
// each is tried once.
func TestAPassEndsThoughABatchOfTitlesHasNoPlace(t *testing.T) {
	c := newRetryCatalog(t)
	// Episodes of no series: no folder in the tree.
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_items (id, type, title, createdat, modifiedat, recordedat)
		SELECT 'nowhere-' || n, 'episode', 'x', '2000-01-01', '2000-01-01', now() FROM generate_series(1, $1::int) n`, projectorBatch)
	if items, people, err := c.pass(t); err != nil || items != 6 || people != 3 {
		t.Errorf("the pass: %d items, %d people, %v; want 6 and 3", items, people, err)
	}
}
