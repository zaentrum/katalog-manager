package moves

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// world is a catalog with the storages media and fast, and the moves of its
// titles.
type world struct {
	t    testing.TB
	st   *store.Store
	cfg  config.Config
	two  *storagetest.Two
	s    *Service
	mu   sync.Mutex
	late time.Duration // how much later than it is the service thinks it is
	// stopped is the time it is for the service but for late (clock), the zero time for
	// the one it is.
	stopped time.Time
	// has is what each title's folder holds, by its folder below a storage's top:
	// the files that must be somewhere, whole.
	has map[string]map[string]string
}

// each runs do for 1 and every step further until it answers false: each time in a
// test of its own, whose connections to the database are closed after it.
func each(t *testing.T, step int, do func(t *testing.T, n int) bool) {
	t.Helper()
	for n := 1; ; n += step {
		more := false
		if !t.Run(fmt.Sprint(n), func(t *testing.T) { more = do(t, n) }) || !more {
			return
		}
	}
}

func newWorld(t testing.TB) *world {
	t.Helper()
	return newWorldOn(t, t.TempDir()+"/fast", patient)
}

// How long the storages of these tests may take to answer. An access that is made to hang
// is waited for no longer than limit, which on a machine that is busy one that isn't may
// take as well: every other test is patient.
const (
	limit   = time.Second
	patient = time.Minute
)

// notAnswering is the way a storage goes away in which its accesses hang.
const notAnswering = "not answering"

// newWorldThat is newWorld whose storage is to go away in the way of the name.
func newWorldThat(t testing.TB, way string) *world {
	t.Helper()
	if way == notAnswering {
		return newWorldOn(t, t.TempDir()+"/fast", limit)
	}
	return newWorld(t)
}

// newWorldOn is newWorld with the storage fast at the folder fast, and storages that may
// take limit to answer.
func newWorldOn(t testing.TB, fast string, limit time.Duration) *world {
	t.Helper()
	w := &world{t: t, st: storetest.Open(t), has: map[string]map[string]string{}}
	dir := t.TempDir()
	w.cfg = config.Config{LibraryRoot: dir + "/media", WorkRoot: dir + "/media/.work", ArrivalsRoot: dir + "/media/.work/incoming"}
	storetest.Exec(t, w.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2'), ('rate', 'library.move.rate', '0')`)
	w.two = storagetest.NewWithin(t, w.st, &w.cfg, fast, limit)
	w.s = w.instance()
	return w
}

// instance is the service as a katalog-manager that was just started has it.
func (w *world) instance() *Service {
	s := New(w.st, w.cfg)
	s.every, s.look, s.asks, s.retry, s.rest, s.tries = 5*time.Millisecond, 0, 0, 0, 0, make([]time.Duration, len(tries))
	s.now = func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		if !w.stopped.IsZero() {
			return w.stopped.Add(w.late)
		}
		return time.Now().Add(w.late)
	}
	return s
}

// clock stops the service's clock at hour o'clock, in the zone the hours are read in,
// of a day of its own, so that a test does not hang on when it is run: only later moves
// it on. What the titles left was left then.
func (w *world) clock(hour int) {
	w.t.Helper()
	w.mu.Lock()
	w.stopped, w.late = time.Date(2026, 6, 10, hour, 0, 0, 0, time.Local), 0
	w.mu.Unlock()
	w.exec(`UPDATE com_nalet_katalog_storagemoves SET switchedat = $1 WHERE switchedat IS NOT NULL`, w.stopped)
}

func (w *world) later(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.late += d
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	storetest.Exec(w.t, w.st, sql, args...)
}

func (w *world) count(sql string, args ...any) int {
	w.t.Helper()
	return storetest.Count(w.t, w.st, sql, args...)
}

func (w *world) set(key, value string) {
	w.t.Helper()
	w.exec(`DELETE FROM com_nalet_katalog_settings WHERE key = $1`, key)
	w.exec(`INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES (left($1::text, 36), $1::text, $2)`, key, value)
}

func (w *world) write(path, content string) {
	w.t.Helper()
	librarytest.Write(w.t, path, []byte(content))
	old := time.Date(2026, 3, 1, 12, 0, 0, 123000000, time.UTC)
	must(w.t, os.Chtimes(path, old, old))
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

const (
	film   = "3f0c0000-0000-4000-8000-000000000001"
	other  = "3f0c0000-0000-4000-8000-000000000002"
	series = "5e1e0000-0000-4000-8000-000000000001"
	ep1    = "5e1e0000-0000-4000-8000-0000000000e1"
	ep2    = "5e1e0000-0000-4000-8000-0000000000e2"
	ep3    = "5e1e0000-0000-4000-8000-0000000000e3"
)

func of(id, kind string) string { return id[:24] + kind + id[25:] }

func versionOf(id string) string { return of(id, "a") }
func sourceOf(id string) string  { return of(id, "b") }

func sha(content string) string {
	h := sha256.Sum256([]byte(content))
	return hex.EncodeToString(h[:])
}

func folder(id, of string) string {
	if of != "" {
		return "series/" + of[:2] + "/" + of + "/episodes/" + id
	}
	return "movies/" + id[:2] + "/" + id
}

// movie makes the film id on media: an original with its hash on record, a package,
// its texts, a picture, an event.
func (w *world) movie(id string) string {
	w.t.Helper()
	storetest.AddItem(w.t, w.st, id, "movie", "Sintel "+id[len(id)-1:], "")
	return w.titled(id, folder(id, ""))
}

// titled gives the title id its files in the folder rel of media.
func (w *world) titled(id, rel string) string {
	w.t.Helper()
	dir, v, s := filepath.Join(w.two.Media, rel), versionOf(id), sourceOf(id)
	content := "the film " + id + strings.Repeat(".", 200)
	w.write(dir+"/item.json", `{"itemId": "`+id+`"}`)
	w.write(dir+"/metadata.json", `{"of": "`+id+`"}`)
	w.write(dir+"/metadata/poster.jpg", "a picture of "+id)
	w.write(dir+"/events/20260301T120000Z-00000001-taken/event.json", `{}`)
	librarytest.WriteSource(w.t, library.SourceDir(dir, s), librarytest.Recorded(map[string]any{"sourceId": s,
		"file": map[string]any{"fixity": map[string]any{"sha256": sha(content), "qh1": "sha256:" + strings.Repeat("0", 64)}}}), nil)
	librarytest.WriteVersion(w.t, library.VersionDir(dir, v), librarytest.Version{VersionID: v, PackageID: of(id, "c"), SourceIDs: []string{s},
		CreatedAt: "2026-03-01T12:00:00Z"})
	original := library.VersionDir(dir, v) + "/original.mkv"
	w.write(original, content)
	size, qh1, err := library.QH1(original)
	must(w.t, err)
	w.exec(`INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, qh1, state, recordedat, recorddir)
		VALUES ($1, $2, 'film.mkv', $3, $4, $5, 'present', now(), $6)`, s, id, original, size, qh1, library.SourceDir(dir, s))
	w.exec(`INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3], 'complete', $4, $5, now())`, v, id, s, of(id, "c"), library.VersionDir(dir, v))
	w.exec(`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, sourceid, filemodifiedat)
		VALUES ($1, $2, $3, $4, true, 'primary', $5, '2026-03-01T12:00:00Z')`, of(id, "d"), id, original, size, s)
	w.exec(`INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind, versionid)
		VALUES ($1, $2, $3, 1, false, 'packaged', $4)`, of(id, "e"), id, library.VersionDir(dir, v)+"/hls/master.m3u8", v)
	w.exec(`INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES ($1, $2, 'package', 'done')`, of(id, "f"), id)
	w.exec(`UPDATE com_nalet_katalog_items SET recordedat = now(), libraryprojectedat = now() WHERE id = $1`, id)
	w.keep(rel)
	return dir
}

// show makes a series on media with the episodes, each with its files.
func (w *world) show(episodes ...string) string {
	w.t.Helper()
	storetest.AddItem(w.t, w.st, series, "series", "Caminandes", "")
	rel := "series/" + series[:2] + "/" + series
	dir := filepath.Join(w.two.Media, rel)
	w.write(dir+"/item.json", `{"itemId": "`+series+`"}`)
	w.write(dir+"/metadata.json", `{}`)
	w.write(dir+"/metadata/poster.jpg", "a picture")
	must(w.t, os.MkdirAll(dir+"/seasons", 0o755)) // an empty folder
	w.exec(`UPDATE com_nalet_katalog_items SET recordedat = now() WHERE id = $1`, series)
	w.keep(rel)
	for n, id := range episodes {
		storetest.AddItem(w.t, w.st, id, "episode", fmt.Sprintf("Episode %d", n+1), series)
		w.exec(`UPDATE com_nalet_katalog_items SET seasonnumber = 1, episodenumber = $2 WHERE id = $1`, id, n+1)
		w.titled(id, folder(id, series))
	}
	return dir
}

// keep notes what the folder rel of media holds as what must stay whole.
func (w *world) keep(rel string) {
	w.t.Helper()
	w.has[rel] = w.holds(filepath.Join(w.two.Media, rel))
}

// holds is what the folder dir holds, its files' contents and dates; the episodes of
// a series are no part of its folder.
func (w *world) holds(dir string) map[string]string {
	w.t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && filepath.Dir(path) == dir && d.Name() == "episodes" {
				return fs.SkipDir
			}
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(path, dir+"/")] = string(b) + " of " + fi.ModTime().UTC().Format(time.RFC3339Nano)
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		w.t.Fatal(err)
	}
	return out
}

// lies is the top of the storage the catalog keeps the title id on.
func (w *world) lies(id string) string {
	w.t.Helper()
	on, err := store.StorageOf(context.Background(), w.st.Pool(), id)
	must(w.t, err)
	if on == storagetest.FastID {
		return w.two.Fast
	}
	return w.two.Media
}

func idOf(rel string) string { return filepath.Base(rel) }

// whole fails the test unless each title is whole at the place the catalog names,
// and every path the catalog has of it leads there.
func (w *world) whole(when string) {
	w.t.Helper()
	for rel, want := range w.has {
		top := w.lies(idOf(rel))
		if got := w.holds(filepath.Join(top, rel)); !maps.Equal(got, want) {
			w.t.Fatalf("%s: %s on %s is not whole: %s", when, rel, filepath.Base(top), differ(got, want))
		}
		w.paths(when, idOf(rel), filepath.Join(top, rel))
	}
}

// paths fails the test unless the catalog's paths of the title id lie in dir, and
// are there.
func (w *world) paths(when, id, dir string) {
	w.t.Helper()
	rows, err := w.st.Pool().Query(context.Background(), `SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = $1
		UNION SELECT dir FROM com_nalet_katalog_itemversions WHERE item_id = $1 AND dir IS NOT NULL
		UNION SELECT arrivalpath FROM com_nalet_katalog_itemsources WHERE item_id = $1 AND arrivalpath IS NOT NULL
		UNION SELECT recorddir FROM com_nalet_katalog_itemsources WHERE item_id = $1 AND recorddir IS NOT NULL`, id)
	must(w.t, err)
	defer rows.Close()
	for rows.Next() {
		var path string
		must(w.t, rows.Scan(&path))
		if !strings.HasPrefix(path, dir+"/") {
			w.t.Fatalf("%s: the catalog has %s of %s, which lies in %s", when, path, id, dir)
		}
		if _, err := os.Stat(path); err != nil {
			w.t.Fatalf("%s: %v", when, err)
		}
	}
}

func differ(got, want map[string]string) string {
	var out []string
	for rel := range want {
		if g, there := got[rel]; !there {
			out = append(out, "no "+rel)
		} else if g != want[rel] {
			out = append(out, fmt.Sprintf("%s is %q, not %q", rel, g, want[rel]))
		}
	}
	for rel := range got {
		if _, there := want[rel]; !there {
			out = append(out, "besides "+rel)
		}
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

func (w *world) order(id, to string) []store.StorageMove {
	w.t.Helper()
	out, err := w.s.Order(context.Background(), id, to, "tester")
	must(w.t, err)
	return out
}

func (w *world) pass() {
	w.t.Helper()
	must(w.t, w.s.Pass(context.Background()))
}

// settles is pass, again as long as a storage counted as away in it: on a machine that
// is busy an access may take longer than a short limit, and the moves wait then.
func (w *world) settles() {
	w.t.Helper()
	for n := 0; ; n++ {
		storagetest.Answers(w.two.Set, w.two.Media)
		storagetest.Answers(w.two.Set, w.two.Fast)
		began := time.Now()
		w.s.sweepsNow()
		w.pass()
		if !w.away(began) || n == 20 {
			return
		}
	}
}

// away reports whether a storage is away, or was since began.
func (w *world) away(began time.Time) bool {
	return storage.WasAway(context.Background(), began, w.two.Media, w.two.Fast) != nil
}

// comes runs passes until the step that is waited for was met: on a machine that is busy
// a storage may count as away before the work comes to it, and the pass ends then.
func (w *world) comes(met func() bool) {
	w.t.Helper()
	for range 20 {
		began := time.Now()
		w.pass()
		if met() {
			return
		}
		if !w.away(began) {
			break
		}
		storagetest.Answers(w.two.Set, w.two.Media)
		storagetest.Answers(w.two.Set, w.two.Fast)
	}
	w.t.Fatalf("the step was not met: %q", w.move(film))
}

// move is the row of the title id's move that is not carried out, or else of its old
// folder: its state and its reason, "" for none.
func (w *world) move(id string) string {
	w.t.Helper()
	all, err := w.st.MovesIn(context.Background(), store.MoveWaiting, store.MoveCopying, store.MoveChecking, store.MoveStays, store.MoveMoved)
	must(w.t, err)
	is := ""
	for _, m := range all {
		if m.ItemID == id && (is == "" || m.State != store.MoveMoved) {
			is = strings.TrimSpace(m.State + " " + m.Reason)
		}
	}
	return is
}

func (w *world) moves(id, want string) {
	w.t.Helper()
	if is := w.move(id); is != want {
		w.t.Fatalf("the move of %s: %q, not %q", id, is, want)
	}
}

// files are the files below dir, by their paths in it.
func (w *world) files(dir string) []string {
	w.t.Helper()
	var out []string
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, strings.TrimPrefix(path, dir+"/"))
		}
		return nil
	})
	return out
}

// clean fails the test where a copy is left on either storage.
func (w *world) clean(when string) {
	w.t.Helper()
	for _, top := range []string{w.two.Media, w.two.Fast} {
		if left, _ := os.ReadDir(top + "/.work/moving"); len(left) > 0 {
			w.t.Fatalf("%s: %s/.work/moving holds %v", when, filepath.Base(top), left)
		}
	}
}

// gone fails the test where the folder rel is there still on the storage with the
// top.
func (w *world) gone(when, top, rel string) {
	w.t.Helper()
	if _, err := os.Lstat(filepath.Join(top, rel)); !os.IsNotExist(err) {
		w.t.Fatalf("%s: %s is there still on %s: %v, %v", when, rel, filepath.Base(top), err, w.files(filepath.Join(top, rel)))
	}
}

// oneOrNothing fails the test where the folder of a title holds some of its files at
// the storage with the top and not all of them.
func (w *world) oneOrNothing(when, top string) {
	w.t.Helper()
	for rel, want := range w.has {
		if got := w.holds(filepath.Join(top, rel)); len(got) > 0 && !maps.Equal(got, want) {
			w.t.Fatalf("%s: some of %s is on %s: %s", when, rel, filepath.Base(top), differ(got, want))
		}
	}
}

// trash are the folders in the trash of the storage with the top, by their names.
func (w *world) trash(top string) []string {
	w.t.Helper()
	all, err := filepath.Glob(top + "/.work/trash/*/*")
	must(w.t, err)
	return all
}

// losesLock ends the connection that holds the lock of whoever moves titles, and is
// until nobody holds it.
func (w *world) losesLock() {
	w.t.Helper()
	const held = `FROM pg_locks l WHERE l.locktype = 'advisory' AND l.granted
		AND l.objid = (hashtext('katalog-moves/run/' || current_schema())::bigint & 4294967295)::oid`
	w.exec(`SELECT pg_terminate_backend(l.pid) ` + held)
	for range 2000 {
		if w.count(`SELECT count(*) `+held) == 0 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	w.t.Fatal("the lock is held still")
}

// swept has the next pass look for copies nobody wants.
func (s *Service) sweepsNow() *Service {
	s.swept = time.Time{}
	return s
}

// killed is a service that is stopped at once: a step of it panics with this.
type killed struct{}

// dies runs a pass that ends at the nth step it takes, and is what that step was, ""
// where it took fewer.
func (w *world) dies(nth int) (step string) {
	w.t.Helper()
	n := 0
	w.s.at = func(at string) {
		if n++; n == nth {
			step = at
			panic(killed{})
		}
	}
	defer func() {
		w.s = w.instance() // another process
		if r := recover(); r != nil {
			if _, ok := r.(killed); !ok {
				panic(r)
			}
		}
	}()
	w.pass()
	return ""
}

// ends has the moves come to their end: the titles lie on to, whole, and nothing of
// them is left anywhere else.
func (w *world) ends(when, to string) {
	w.t.Helper()
	w.settles()
	w.whole(when)
	for rel := range w.has {
		if top := w.lies(idOf(rel)); top != to {
			w.t.Fatalf("%s: %s lies on %s: %s", when, rel, filepath.Base(top), w.move(idOf(rel)))
		}
	}
	w.later(Kept + time.Hour)
	w.settles()
	w.whole(when + ", a day later")
	w.clean(when)
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves`); n != 0 {
		w.t.Fatalf("%s: %d moves are left", when, n)
	}
	from := w.two.Media
	if to == from {
		from = w.two.Fast
	}
	for rel := range w.has {
		w.gone(when, from, rel)
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
		w.t.Fatalf("%s: %d places are promised still", when, n)
	}
}

// moved has everything there is go to fast, and its old folders go.
func (w *world) moved() {
	w.t.Helper()
	for rel := range w.has {
		w.order(idOf(rel), "fast")
	}
	w.ends("moved", w.two.Fast)
}

// restored has the catalog say again that the titles in the folders rels lie on
// media, as an older backup of it does, and know of no move.
func (w *world) restored(rels ...string) {
	w.t.Helper()
	must(w.t, pgx.BeginFunc(context.Background(), w.st.Pool(), func(tx pgx.Tx) error {
		for _, rel := range rels {
			f := store.MovedFolder{From: filepath.Join(w.two.Fast, rel), To: filepath.Join(w.two.Media, rel)}
			f.But = filepath.Join(f.From, "episodes")
			if err := store.MovePaths(context.Background(), tx, []store.MovedFolder{f}); err != nil {
				return err
			}
			if err := store.MoveItems(context.Background(), tx, "", []string{idOf(rel)}); err != nil {
				return err
			}
		}
		_, err := tx.Exec(context.Background(), `DELETE FROM com_nalet_katalog_storagemoves`)
		return err
	}))
	w.s = w.instance()
}

func code(err error) string {
	if no, ok := err.(*storage.Refused); ok {
		return no.Code
	}
	return fmt.Sprint(err)
}
