// Package storagetest gives a test a catalog with a second storage, and takes a
// storage away as it goes away in life: missing, empty, another's, or without
// an answer.
package storagetest

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Limit is how long a storage of a test may take to answer.
const Limit = 250 * time.Millisecond

// Patience is how long a storage of a test may take once a test looks at it no
// more (Two.Patient), and how long one is waited for that is to answer again.
const Patience = 30 * time.Second

// The ids of the two storages, and of the platform their marks name.
const (
	MediaID  = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	FastID   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	Platform = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
)

// GB is a gigabyte.
const GB = int64(1) << 30

// Two are the storages of a catalog that has two: media, the library's own, and
// fast.
type Two struct {
	Set *storage.Set
	// Media and Fast are their tops.
	Media, Fast string

	Stalls
	patient atomic.Bool // PatientElsewhere was called
	mu      sync.Mutex
	room    map[string][2]int64
	limit   map[string]int64 // what may lie on a storage, whatever room it says it has
	// all are the storages, and first the folders on the first one, as Set was
	// given them.
	all   []storage.Storage
	first []string
}

// Stalls has the accesses to a storage not come back. The zero value stalls
// none.
type Stalls struct {
	mu    sync.Mutex
	over  map[string]chan struct{}
	held  func(op, path string) bool // which accesses Hold keeps, until owed is closed
	owed  chan struct{}
	slow  func(op, path string) time.Duration // how much longer Slow has an access take
	ended bool
}

// Before is for storage.Hooks: it keeps an access to a storage that does not
// answer for as long as that is so.
func (s *Stalls) Before(op, path string) {
	s.mu.Lock()
	var over chan struct{}
	var longer time.Duration
	if s.slow != nil {
		longer = s.slow(op, path)
	}
	if s.held != nil && s.held(op, path) {
		over = s.owed
	}
	for root, ch := range s.over {
		if path == root || strings.HasPrefix(path, root+"/") {
			over = ch
		}
	}
	s.mu.Unlock()
	time.Sleep(longer)
	if over == nil {
		return
	}
	<-over
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ended { // the test's folders go: nothing is done there any more
		runtime.Goexit()
	}
}

// Stall has no access to the storage whose top is root come back, as those of a
// share whose server is off: they block, and return no error. What it returns
// has the storage answer again, those that wait too.
func (s *Stalls) Stall(root string) (back func()) {
	over := make(chan struct{})
	real, err := filepath.EvalSymlinks(root) // a file is asked for by its real path too
	if err != nil {
		real = root
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.over == nil {
		s.over = map[string]chan struct{}{}
	}
	s.over[root], s.over[real] = over, over
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.over[root] == over {
			delete(s.over, root)
			delete(s.over, real)
			close(over)
		}
	}
}

// Hold has the accesses that is says alone not come back, one Hold at a time: as
// what a share still owes once it answers everything else again. What it returns
// lets them come back, and be carried out.
func (s *Stalls) Hold(is func(op, path string) bool) (back func()) {
	over := make(chan struct{})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held, s.owed = is, over
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.owed == over {
			s.held, s.owed = nil, nil
			close(over)
		}
	}
}

// Slow has each access take as much longer as by answers for it, as on a disk
// that is busy: it comes back.
func (s *Stalls) Slow(by func(op, path string) time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.slow = by
}

// keeps reports whether accesses to the storage whose top is root are kept from
// coming back: it does not answer, or a Hold keeps some.
func (s *Stalls) keeps(root string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, stalled := s.over[root]
	return stalled || s.held != nil
}

// Answers waits until the storage of set at root answers again: right after it is
// back, what it was asked while it was away is still to be answered.
func Answers(set *storage.Set, root string) {
	d := set.Holding(root)
	for end := time.Now().Add(Patience); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if d == nil || d.Ask(context.Background()) == nil {
			return
		}
	}
}

// Stall is Stalls.Stall; the storage has answered once it is back.
func (s *Two) Stall(root string) (back func()) {
	over := s.Stalls.Stall(root)
	return func() { over(); Answers(s.Set, root) }
}

// Hold is Stalls.Hold; both storages have answered once it is back, and what was
// held is carried out, also where nothing waited for it.
func (s *Two) Hold(is func(op, path string) bool) (back func()) {
	over := s.Stalls.Hold(is)
	return func() {
		over()
		time.Sleep(50 * time.Millisecond)
		Answers(s.Set, s.Media)
		Answers(s.Set, s.Fast)
	}
}

// Reach has do, which holds the nth access of what it does and answers how many
// there were, do it anew until it gets there: what is given up on before that, as
// the disk of a busy machine once in a while is, ends it early, with nothing
// held. It fails the test where do gets there in none of five.
func Reach(t testing.TB, nth int, do func() int) {
	t.Helper()
	n := 0
	for range 5 {
		if n = do(); n >= nth {
			return
		}
	}
	t.Errorf("access %d is not reached: there were %d", nth, n)
}

// Hang is a storage that stops answering in the middle of something.
type Hang struct {
	mu    sync.Mutex
	n     int
	at    string
	began time.Time
	back  func()
}

// HangFrom has no access to the storage whose top is root come back from the nth
// on, 0 for none: they are counted.
func (s *Two) HangFrom(root string, nth int) *Hang {
	h := &Hang{}
	h.back = s.Hold(func(op, path string) bool {
		if path != root && !strings.HasPrefix(path, root+"/") {
			return false
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.n++; h.n == nth {
			h.at, h.began = op+" "+strings.TrimPrefix(path, root), time.Now()
		}
		return nth > 0 && h.n >= nth
	})
	return h
}

// Over has the storage answer again, and is how many accesses there were, which
// one was the first not to come back, and how long that was ago: "" and 0 where
// there were fewer, as who asks for a mark at once with another has one answer.
func (h *Hang) Over() (n int, at string, ago time.Duration) {
	h.mu.Lock()
	if n, at = h.n, h.at; at != "" {
		ago = time.Since(h.began)
	}
	h.mu.Unlock()
	h.back()
	return n, at, ago
}

// End is called when the test ends: what still waits ends, and does nothing.
func (s *Stalls) End() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ended = true
	if s.owed != nil {
		close(s.owed)
		s.held, s.owed = nil, nil
	}
	closed := map[chan struct{}]bool{}
	for root, over := range s.over {
		if delete(s.over, root); !closed[over] {
			closed[over] = true
			close(over)
		}
	}
}

// New makes the second storage fast in the folder fast for the catalog st, whose
// library is cfg's, and has cfg know both. Both answer. It is called before a
// service is given cfg.
func New(t testing.TB, st *store.Store, cfg *config.Config, fast string) *Two {
	t.Helper()
	return NewWithin(t, st, cfg, fast, Limit)
}

// NewWithin is New with storages that may take limit to answer: for tests that write
// and sync so much that the disk of a busy machine once in a while takes longer than
// Limit.
func NewWithin(t testing.TB, st *store.Store, cfg *config.Config, fast string, limit time.Duration) *Two {
	t.Helper()
	media := filepath.Clean(cfg.Roots(true).Library)
	s := &Two{Set: &storage.Set{}, Media: media, Fast: fast, limit: map[string]int64{},
		room: map[string][2]int64{media: {1000 * GB, 500 * GB}, fast: {1000 * GB, 500 * GB}}}
	s.hook(t, limit)
	for _, dir := range []string{media, fast + "/movies", fast + "/series", fast + "/.work/incoming", fast + "/.work/extras",
		fast + "/.work/replace", fast + "/.work/trash"} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	all := []storage.Storage{{ID: MediaID, Name: storage.First, Root: media, NewTitles: true, LeaveFree: 1, WhenFull: storage.Wait, FinishedTo: storage.Stay},
		{ID: FastID, Name: "fast", Root: fast, LeaveFree: 5, WhenFull: storage.Wait, FinishedTo: storage.Stay}}
	for _, is := range all {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
			VALUES ($1, $2, $3, $4, $5)`, is.ID, is.Name, is.NewTitles, is.LeaveFree, is.WhenFull)
		if _, err := storage.WriteMark(is.Root, storage.Mark{Platform: Platform, Storage: is.ID, Name: is.Name}); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('platform', $1, $2)`,
		store.PlatformSetting, Platform)
	r := cfg.Roots(true)
	s.all, s.first = all, []string{cfg.Share, r.Work, r.Arrivals, r.Extras}
	s.Set.Put(Platform, s.all, s.first...)
	volumes := map[string]string{"fast": fast}
	for name, at := range cfg.LibraryVolumes {
		volumes[name] = at
	}
	cfg.Storages, cfg.LibraryVolumes = s.Set, volumes
	s.Ask(t)
	t.Cleanup(func() {
		s.End()
		s.Set.Put("", nil)
	})
	return s
}

// hook has the storages that are made from now on take limit to answer.
func (s *Two) hook(t testing.TB, limit time.Duration) {
	storage.Hook(t, storage.Hooks{LimitOf: func(root string) time.Duration {
		if s.patient.Load() && !s.keeps(root) {
			return Patience
		}
		return limit
	}, OneCase: true, Before: s.Before, Refuse: s.refuse, Room: func(root string) (int64, int64, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.room[root][0], s.room[root][1], nil
	}})
}

// PatientElsewhere has a storage take up to its limit only while Stall or Hold
// keeps accesses to it from coming back, and up to Patience otherwise, from now
// on: for a test that takes a storage away and has work done on another, or on
// that one once it is back. The disk of a busy machine once in a while takes
// longer than Limit, and a slow disk is not one that is away.
func (s *Two) PatientElsewhere() { s.patient.Store(true) }

// Patient has both storages take up to Patience from now on, for what a test does
// once their limit is not what it looks at: the disk of a busy machine once in a
// while takes longer than Limit to write, and what is given up on then keeps its
// storage away until it has come back. It first waits until both answer, that is,
// until whatever was given up on has come back, and fails the test where one does
// not.
func (s *Two) Patient(t testing.TB) {
	t.Helper()
	for _, root := range []string{s.Media, s.Fast} {
		Answers(s.Set, root)
		if err := s.Set.Holding(root).Ask(context.Background()); err != nil {
			t.Fatalf("still not there: %v", err)
		}
	}
	s.hook(t, Patience)
	s.Set.Put("", nil) // a storage the set keeps keeps its limit
	s.Set.Put(Platform, s.all, s.first...)
	s.Ask(t)
}

// KeepOnFast has the title id be kept on the storage fast, with the folders dirs
// of the storage media, which go to the same places there: as a title that was
// taken in there. A folder that is not there is left out.
func (s *Two) KeepOnFast(t testing.TB, st *store.Store, id string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		if _, err := os.Lstat(dir); dir == "" || os.IsNotExist(err) {
			continue
		}
		to := s.OnFast(dir)
		must(t, os.MkdirAll(filepath.Dir(to), 0o755))
		must(t, os.Rename(dir, to))
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = $2 WHERE id = $1`, id, FastID)
	for _, of := range []string{"playbackassets.path", "itemsources.arrivalpath", "itemsources.recorddir", "itemsources.trashpath",
		"itemversions.dir", "subtitleassets.path", "itemextras.sourcepath", "itemextras.packagepath", "itemextras.recordpath"} {
		table, col, _ := strings.Cut(of, ".")
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_`+table+` SET `+col+` = $3 || substr(`+col+`, length($2) + 1)
			WHERE item_id = $1 AND starts_with(`+col+`, $2)`, id, s.Media+"/", s.Fast+"/")
	}
}

// OnFast is the place on the storage fast that path is on the storage media.
func (s *Two) OnFast(path string) string { return s.Fast + strings.TrimPrefix(path, s.Media) }

// Ask asks both storages, as the service does every 15 seconds.
func (s *Two) Ask(t testing.TB) {
	t.Helper()
	s.Set.AskAll(context.Background())
}

// Room has the storage whose top is root be of size bytes, with free of them
// free.
func (s *Two) Room(root string, size, free int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.room[root] = [2]int64{size, free}
}

// Takes has no more than bytes lie on the storage whose top is root, 0 for as much as
// there is: it refuses a write past that, whatever room it says it has (Room), as a share
// with a limit does.
func (s *Two) Takes(root string, bytes int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.limit[root] = bytes; bytes == 0 {
		delete(s.limit, root)
	}
}

func (s *Two) refuse(path string, n int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for root, most := range s.limit {
		if !strings.HasPrefix(path, root+"/") {
			continue
		}
		used := int64(n)
		if err := filepath.WalkDir(root, func(_ string, e os.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() {
				return err
			}
			fi, err := e.Info()
			if err == nil {
				used += fi.Size()
			}
			return err
		}); err != nil {
			return err
		}
		if used > most {
			return syscall.ENOSPC
		}
	}
	return nil
}

// Way is a way a storage is away.
type Way struct {
	Name string
	take func(t testing.TB, s *Two, root string) (back func())
}

// Take takes the storage whose top is root away, and returns what brings it
// back, as it was, and has it asked, as the service does within 15 seconds.
func (w Way) Take(t testing.TB, s *Two, root string) (back func()) {
	t.Helper()
	is := w.take(t, s, root)
	return func() { is(); Answers(s.Set, root) }
}

// Ways are the ways a storage is away.
var Ways = []Way{
	{"missing", func(t testing.TB, _ *Two, root string) func() { return aside(t, root) }},
	{"empty", func(t testing.TB, _ *Two, root string) func() {
		back := aside(t, root)
		must(t, os.Mkdir(root, 0o755))
		return func() { must(t, os.RemoveAll(root)); back() }
	}},
	{"another's", func(t testing.TB, _ *Two, root string) func() {
		back := aside(t, root)
		// Another platform's volume, with the folders of a library on it.
		for _, dir := range []string{"/movies", "/series", "/.work/incoming", "/.work/trash"} {
			must(t, os.MkdirAll(root+dir, 0o755))
		}
		if _, err := storage.WriteMark(root, storage.Mark{Platform: "another", Storage: FastID, Name: filepath.Base(root)}); err != nil {
			t.Fatal(err)
		}
		return func() { must(t, os.RemoveAll(root)); back() }
	}},
	{"not answering", func(_ testing.TB, s *Two, root string) func() { return s.Stall(root) }},
}

// aside moves the storage's folder away, and back.
func aside(t testing.TB, root string) func() {
	must(t, os.Rename(root, root+".aside"))
	return func() { must(t, os.Rename(root+".aside", root)) }
}

func must(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Files is every file under root with what is in it, one a line: what a test
// compares before and after. It asks the disk itself, also of a storage that
// answers nobody else.
func Files(t testing.TB, root string) string {
	t.Helper()
	var b strings.Builder
	if err := filepath.WalkDir(root, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		what := "a link"
		if e.Type().IsRegular() {
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			what = string(raw)
		}
		b.WriteString(rel + ": " + what + "\n")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b.String()
}
