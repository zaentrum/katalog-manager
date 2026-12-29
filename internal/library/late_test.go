package library

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
)

// changes are the kinds of access that change something on a storage. What is synced
// or closed here was opened to be read, or was written before.
var changes = []string{"remove", "rename", "link", "symlink", "mkdir", "write"}

// A pass whose storage stops answering in the middle waits for nothing more there:
// it ends within three limits, wherever that is.
func TestL_C23_APassEndsSoonWhereAStorageHangs(t *testing.T) {
	long := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	one := func(t *testing.T, nth int) int {
		s := newStored(t)
		s.set(t, SettingSupersededGrace, "0")
		s.aSuperseded(t, 1)
		s.inTrash(t, "a", long, long)
		h := s.two.HangFrom(s.two.Media, nth)
		rep := s.passKeeping(t)
		n, at, took := h.Over()
		if nth > 0 && took > 3*storagetest.Limit {
			t.Errorf("it hangs from %s on: %v; %+v", at, took, rep)
		}
		return n
	}
	all := one(t, 0)
	for nth := 1; nth <= all; nth += max(1, all/12) {
		one(t, nth)
	}
}

// Whichever change of a pass is given up on and carried out later, the passes after
// it lose nothing (change L.C23): until it has come back they change nothing on its
// storage, and then they go on with what it left. The pass retires an original into
// the trash and out of it, removes a replaced version, and empties an old day.
func TestL_C23_NoLateChangeOfARetirementLosesAFile(t *testing.T) {
	long := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	// one has the nth change of a pass held, 0 for none, and answers how many there were.
	one := func(t *testing.T, nth int) (n int) {
		s := newStored(t)
		if nth == 0 {
			s.two.Patient(t) // this one only counts
		}
		s.set(t, SettingSupersededGrace, "0")
		s.set(t, SettingTrashGrace, "0")
		_, replaced := s.aSuperseded(t, 1)
		trash := s.inTrash(t, "a", long, long)
		raw, err := os.ReadFile(s.original)
		if err != nil {
			t.Fatal(err)
		}
		film := "Example Film.mkv: " + string(raw)
		version, further := storagetest.Files(t, s.versionDir), storagetest.Files(t, s.two.Fast)
		held := ""
		back := s.two.Hold(func(op, path string) bool {
			if !slices.Contains(changes, op) || !strings.HasPrefix(path, s.two.Media+"/") {
				return false
			}
			n++
			if n == nth {
				held = op + " " + strings.TrimPrefix(path, s.two.Media)
			}
			return n == nth
		})
		rep, err := s.r.Pass(context.Background())
		if nth == 0 && err != nil {
			t.Fatalf("untouched: %+v, %v", rep, err)
		}
		// whole holds what must hold at any time: the original is somewhere, or was
		// noted as deleted, and nothing else is touched.
		whole := func(when string) {
			t.Helper()
			if o := s.source(t, rtSource); o.State != SourceDeleted && !strings.Contains(storagetest.Files(t, s.two.Media), film) {
				t.Errorf("%s: %s: the original is nowhere, and is %s", held, when, o.State)
			}
			if storagetest.Files(t, s.versionDir) != version || storagetest.Files(t, s.two.Fast) != further {
				t.Errorf("%s: %s: another file than those that go was touched", held, when)
			}
			if step := s.step(t, rtFilm); strings.HasPrefix(step, "failed") {
				t.Errorf("%s: %s: the step: %s", held, when, step)
			}
		}
		again := func() Report {
			s.r = NewRetirer(s.st.Pool(), s.cfg, processing.New(s.st.Pool())) // none of its rests
			return s.passKeeping(t)
		}
		whole("given up on")
		if n < nth {
			back()
			return n // the pass ended before its nth change: nothing of it is held
		}
		if nth > 0 {
			before := storagetest.Files(t, s.two.Media)
			s.two.Ask(t) // the storage answers
			if rep := again(); rep.Originals+rep.Versions+rep.Purged+rep.Failed != 0 || storagetest.Files(t, s.two.Media) != before {
				t.Errorf("%s: a pass before it has come back: %+v", held, rep)
			}
		}
		back()
		whole("carried out")
		// What the passes after it do is looked at, not how soon the disk does
		// it: one given up on for being slow would have the next do nothing.
		s.two.Patient(t)
		for range 2 {
			again()
			whole("a pass after it")
		}
		if o := s.source(t, rtSource); o.State != SourceDeleted || exists(s.original) || exists(replaced) || exists(trash) ||
			strings.Contains(storagetest.Files(t, s.two.Media), film) {
			t.Errorf("%s: at the end the original is %s, at its place %v; the replaced version is there %v, the old day %v", held,
				o.State, exists(s.original), exists(replaced), exists(trash))
		}
		return n
	}
	all := one(t, 0)
	t.Logf("%d changes", all)
	if all < 10 {
		t.Fatalf("a pass makes %d changes", all)
	}
	for nth := 1; nth <= all; nth++ {
		storagetest.Reach(t, nth, func() int { return one(t, nth) })
	}
}
