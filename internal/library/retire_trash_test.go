package library

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// What lies in the trash while its disk, or that of the arrivals, is away, and what
// the purge takes of it (retire_move.go, cleanup.go).

// away takes the folder dir away, as a share that is not mounted; with empty the
// folder it is mounted on is there. It answers what brings it back.
func away(t *testing.T, dir string, empty bool) (back func()) {
	t.Helper()
	well(t, os.Rename(dir, dir+".away"))
	if empty {
		well(t, os.MkdirAll(dir, 0o775))
	}
	return func() {
		t.Helper()
		well(t, os.RemoveAll(dir))
		well(t, os.Rename(dir+".away", dir))
	}
}

// otherDisk has the trash lie on another filesystem than the originals.
func otherDisk(t *testing.T, p Paths) {
	t.Helper()
	trash := filepath.Join(p.Work, WorkTrash)
	across := func(do func(from, to string) error) func(from, to string) error {
		return func(from, to string) error {
			if Within(trash, to) != Within(trash, from) {
				return syscall.EXDEV
			}
			return do(from, to)
		}
	}
	renameFile, linkFile = across(os.Rename), across(os.Link)
	t.Cleanup(func() { renameFile, linkFile = os.Rename, os.Link })
}

// An original that a stop left in the trash is not taken for one that is gone while
// the trash is away, or mounted empty: its retirement waits, whatever became of its
// title, and nothing purges it once the trash is there again.
func TestAnOriginalInATrashThatIsAwayIsWaitedFor(t *testing.T) {
	for _, empty := range []bool{false, true} {
		for name, do := range map[string]func(t *testing.T, f *retireFixture){
			"nothing after": func(*testing.T, *retireFixture) {},
			"held after":    func(t *testing.T, f *retireFixture) { f.hold(t, true) },
			"kept after":    func(t *testing.T, f *retireFixture) { f.set(t, SettingOriginals, OriginalsKeep) },
			"its package changed after": func(t *testing.T, f *retireFixture) {
				well(t, os.Remove(filepath.Join(f.versionDir, CompleteFile)))
			},
		} {
			for _, hours := range []int{0, 25} {
				t.Run(name+map[bool]string{false: ", away", true: ", mounted empty"}[empty]+map[int]string{0: "", 25: ", for a day"}[hours], func(t *testing.T) {
					f := newRetireFixture(t)
					f.recordedBefore(t, "maxAudioChannels")
					was := content(t, f.original)
					f.diesAt(t, stepMoved, f.original)
					do(t, f)
					trash := filepath.Join(f.p.Work, WorkTrash)
					back := away(t, trash, empty)
					next := f.another(t)
					_, _ = next.Pass(context.Background())
					s := f.source(t, rtSource)
					if s.State == SourceDeleted {
						t.Fatal("noted as deleted, its trash away")
					}
					if name == "nothing after" && (s.State != SourceRetiring || !strings.Contains(deref(s.Error), "disk of "+trash)) {
						t.Errorf("the source: %s, %q", s.State, deref(s.Error))
					}
					if hours > 0 {
						next.now = func() time.Time { return time.Now().Add(time.Duration(hours) * time.Hour) }
						_, _ = next.Pass(context.Background())
						next.now = time.Now
					}
					back()
					if name == "nothing after" && hours == 0 {
						if rep, err := next.Pass(context.Background()); err != nil || rep.Originals != 1 || len(f.trashed(t)) != 4 {
							t.Errorf("there again: %+v, %v; the trash %v", rep, err, f.trashed(t))
						}
						return
					}
					if name == "nothing after" { // present again after a day; it may be retired anew
						f.set(t, SettingOriginals, OriginalsKeep)
					}
					days(t, next, 6)
					if !exists(f.original) || content(t, f.original) != was || len(f.trashed(t)) != 0 || f.source(t, rtSource).State != SourcePresent {
						t.Errorf("there again: the source %s, the original at its place %v, the trash %v", f.source(t, rtSource).State,
							exists(f.original), f.trashed(t))
					}
				})
			}
		}
	}
}

// A share that gives no hard links has nothing put back by a rename, which could
// overwrite a file that comes there meanwhile: the original stays in the trash, the
// pass and the row name it, and nothing purges it.
func TestNothingIsPutBackByARename(t *testing.T) {
	const theirs = "another film, put here by a person"
	noLinks := func(t *testing.T, f *retireFixture) {
		linkFile = func(string, string) error { return syscall.ENOTSUP }
		renameFile = func(from, to string) error {
			if to == f.original { // comes there right before the rename
				librarytest.Write(t, to, []byte(theirs))
			}
			return os.Rename(from, to)
		}
		t.Cleanup(func() { linkFile, renameFile = os.Link, os.Rename })
	}
	check := func(t *testing.T, f *retireFixture, was, state string) {
		t.Helper()
		_, err := f.r.Pass(context.Background())
		in := f.inTheTrash(t, "Example Film.mkv")
		if exists(f.original) || !exists(in) || content(t, in) != was {
			t.Fatalf("at its place %v, in the trash %v", exists(f.original), f.trashed(t))
		}
		s := f.source(t, rtSource)
		for what, said := range map[string]string{"the pass": errorText(err), "the row": deref(s.Error)} {
			if !strings.Contains(said, in) || !strings.Contains(said, "to be put back by hand") {
				t.Errorf("%s says %q", what, said)
			}
		}
		if s.State != state || deref(s.TrashPath) != filepath.Dir(in) {
			t.Errorf("the source: %s, its trash %q", s.State, deref(s.TrashPath))
		}
		f.hold(t, true) // it is not to go on either
		days(t, f.r, 6)
		if !exists(in) || exists(f.original) {
			t.Errorf("six days on: in the trash %v, at its place %v", exists(in), exists(f.original))
		}
		well(t, os.Rename(in, f.original)) // by hand
		f.pass(t)
		if s := f.source(t, rtSource); s.State != SourcePresent || content(t, f.original) != was || len(f.trashed(t)) != 0 {
			t.Errorf("put back by hand: the source %s, %q; the trash %v", s.State, deref(s.Error), f.trashed(t))
		}
	}
	t.Run("one being retired", func(t *testing.T) {
		f := newRetireFixture(t)
		f.r.limits.rest = 0
		f.recordedBefore(t, "maxAudioChannels")
		was := content(t, f.original)
		noLinks(t, f)
		atStep(t, stepMoved, f.original, func() { f.touched(t) })
		check(t, f, was, SourceRetiring)
	})
	t.Run("one whose retirement was called off", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		was := content(t, f.original)
		in := filepath.Join(f.p.TrashDir(time.Now(), rtSource), "moving-01234567", "Example Film.mkv")
		well(t, os.MkdirAll(filepath.Dir(in), 0o775))
		well(t, os.Rename(f.original, in))
		noLinks(t, f)
		check(t, f, was, SourcePresent)
	})
	t.Run("an extra's", func(t *testing.T) {
		f, src := goingExtra(t)
		in := filepath.Join(f.p.ExtraTrashDir(time.Now(), theExtra), "moving-01234567", "Trailer.mkv")
		well(t, os.MkdirAll(filepath.Dir(in), 0o775))
		well(t, os.Rename(src, in))
		f.hold(t, true)
		noLinks(t, f)
		if _, err := f.r.Pass(context.Background()); !strings.Contains(errorText(err), "to be put back by hand") || !exists(in) || exists(src) {
			t.Errorf("the pass: %v; in the trash %v, at its place %v", err, exists(in), exists(src))
		}
	})
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A name in the trash is used once: the call that takes away the one an original had
// before it was put back, ending late, finds nothing there, though the original lies in
// the trash again.
func TestALateUnlinkMeetsNoOriginal(t *testing.T) {
	f := newRetireFixture(t)
	f.quick()
	f.r.limits.idle = 200 * time.Millisecond
	f.recordedBefore(t, "maxAudioChannels")
	was := content(t, f.original)
	answers := make(chan struct{})
	first := ""
	atMove = func(step, path string) {
		if path != f.original {
			return
		}
		switch step {
		case stepMoved:
			first = f.inTheTrash(t, "Example Film.mkv")
			f.touched(t) // it is to be put back
		case stepLinked:
			<-answers
		}
	}
	t.Cleanup(func() { atMove = nil })
	_, _ = f.r.Pass(context.Background())
	other := f.another(t)
	second := ""
	came := atStep(t, stepSettled, f.original, func() {
		second = f.inTheTrash(t, "Example Film.mkv")
		close(answers)
		f.overWith(t, rtSource)
	})
	_, _ = other.Pass(context.Background())
	if !came() || first == second || !exists(second) && !exists(f.original) {
		t.Errorf("first %s, then %s: there %v", first, second, exists(second))
	}
	f.hold(t, true)
	days(t, other, 5)
	if exists(f.original) && content(t, f.original) != was || !exists(f.original) && f.source(t, rtSource).State != SourceDeleted {
		t.Errorf("the source %s; at its place %v, the trash %v", f.source(t, rtSource).State, exists(f.original), f.trashed(t))
	}
}
