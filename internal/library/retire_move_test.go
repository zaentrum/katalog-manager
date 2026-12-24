package library

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
)

// An original leaves its place by a rename alone, is asked for again once it lies in
// the trash, and is put back where the title may not go any more (retire_move.go).

// another is another instance of the service on the fixture's catalog and disk.
func (f *retireFixture) another(t *testing.T) *Retirer {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(context.Background(), f.st.Pool().Config().Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	r := NewRetirer(pool, f.cfg, processing.New(pool))
	r.limits, r.extraGate = f.r.limits, f.r.extraGate
	r.limits.rest = 0
	return r
}

// atStep has do happen at the step of the move of the file at path, once; came tells
// that it did.
func atStep(t *testing.T, step, path string, do func()) (came func() bool) {
	t.Helper()
	var did atomic.Bool
	atMove = func(s, p string) {
		if s == step && p == path && did.CompareAndSwap(false, true) {
			do()
		}
	}
	t.Cleanup(func() { atMove = nil })
	return did.Load
}

// stepsOf are the steps the moves of the file at path come to; do happens right
// before the first.
func stepsOf(t *testing.T, path string, do func()) func() []string {
	t.Helper()
	var mu sync.Mutex
	var steps []string
	var once atomic.Bool
	atMove = func(s, p string) {
		if p != path {
			return
		}
		mu.Lock()
		steps = append(steps, s)
		mu.Unlock()
		if s == stepMoving && once.CompareAndSwap(false, true) {
			do()
		}
	}
	t.Cleanup(func() { atMove = nil })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(steps)
	}
}

// diesAt runs a pass of the fixture's job that ends as a process does, at the step of
// the move of the file at path: nothing after it is done, and its transaction ends.
func (f *retireFixture) diesAt(t *testing.T, step, path string) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	f.r.limits.end = 10 * time.Millisecond
	came := atStep(t, step, path, func() {
		stop()
		runtime.Goexit()
	})
	_, _ = f.r.Pass(ctx)
	atMove = nil
	if !came() {
		t.Fatalf("it did not come to: %s", step)
	}
}

// days runs passes of r on each of the days after now.
func days(t *testing.T, r *Retirer, n int) {
	t.Helper()
	for day := range n {
		r.now = func() time.Time { return time.Now().Add(time.Duration(day) * 24 * time.Hour) }
		_, _ = r.Pass(context.Background())
	}
	r.now = time.Now
}

func (f *retireFixture) hold(t *testing.T, held bool) {
	t.Helper()
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = $2 WHERE id = $1`, rtFilm, held)
}

// trashed are the names of the files in the trash, wherever they lie in it.
func (f *retireFixture) trashed(t *testing.T) []string {
	t.Helper()
	return namesIn(t, filepath.Join(f.p.Work, WorkTrash))
}

// namesIn are the names of the files under dir, whatever folder of it a move took
// each into.
func namesIn(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	for _, path := range files(t, dir) {
		out = append(out, filepath.Base(path))
	}
	slices.Sort(out)
	return out
}

// fileOf is where the file name lies under dir, in the folder of its move: a path that
// is not there where it does not.
func fileOf(t *testing.T, dir, name string) string {
	t.Helper()
	for _, path := range files(t, dir) {
		if filepath.Base(path) == name {
			return filepath.Join(dir, path)
		}
	}
	return filepath.Join(dir, "nowhere", name)
}

// inTheTrash is where the file name lies in the trash.
func (f *retireFixture) inTheTrash(t *testing.T, name string) string {
	t.Helper()
	return fileOf(t, filepath.Join(f.p.Work, WorkTrash), name)
}

func content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func well(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// touched has the package's record on the disk not be as it was read.
func (f *retireFixture) touched(t *testing.T) {
	t.Helper()
	when := time.Now().Add(-time.Hour)
	well(t, os.Chtimes(filepath.Join(f.versionDir, CompleteFile), when, when))
}

// A move that takes longer than the database leaves its transaction open keeps the
// title from nothing: it is held, or has another version, by the time its original
// lies in the trash, and the original is put back. One of a title nothing happened
// to is put back too, as nobody could tell, and goes with the next pass.
func TestASlowMoveIsAskedAgain(t *testing.T) {
	for _, grace := range []string{"24h", "0"} {
		for name, do := range map[string]func(t *testing.T, f *retireFixture){
			"held":    func(t *testing.T, f *retireFixture) { f.hold(t, true) },
			"newer":   func(t *testing.T, f *retireFixture) { f.newer(t, rtLaterVersion, rtLaterPackage, stereo) },
			"nothing": func(*testing.T, *retireFixture) {},
		} {
			t.Run(name+", grace "+grace, func(t *testing.T) {
				f := newRetireFixture(t)
				f.set(t, SettingTrashGrace, grace)
				f.r.limits.idle, f.r.limits.rest = 200*time.Millisecond, 0
				f.recordedBefore(t, "maxAudioChannels")
				was := content(t, f.original)
				steps := stepsOf(t, f.original, func() {
					time.Sleep(600 * time.Millisecond)
					do(t, f)
				})
				rep := f.passKeeping(t)
				if want := []string{stepMoving, stepMoved, stepLinked}; rep.Originals != 0 || !slices.Equal(steps(), want) {
					t.Errorf("the pass: %+v; it came to %q, want %q", rep, steps(), want)
				}
				atMove = nil
				if !exists(f.original) || content(t, f.original) != was || len(f.trashed(t)) != 0 {
					t.Fatalf("the original there %v, the trash %v", exists(f.original), f.trashed(t))
				}
				if s := f.source(t, rtSource); s.State != SourceRetiring || !strings.Contains(deref(s.Error), "title after the move of its original: no answer") {
					t.Errorf("the source: %s, %q", s.State, deref(s.Error))
				}
				rep = f.passKeeping(t)
				if name == "nothing" {
					if rep.Originals != 1 || exists(f.original) {
						t.Errorf("the next pass: %+v", rep)
					}
					return
				}
				f.kept(t)
			})
		}
	}
}

// A slow move whose retirement was called off meanwhile leaves the source and the
// step as whoever called it off left them.
func TestASlowMoveOfOneCalledOffSaysNothing(t *testing.T) {
	f := newRetireFixture(t)
	f.r.limits.idle = 200 * time.Millisecond
	f.recordedBefore(t, "maxAudioChannels")
	step := f.step(t, rtFilm)
	atStep(t, stepMoving, f.original, func() {
		time.Sleep(600 * time.Millisecond)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'present', retireeventid = NULL, retireeventat = NULL, trashpath = NULL
			WHERE id = $1`, rtSource)
	})
	f.passKeeping(t)
	if s := f.source(t, rtSource); s.State != SourcePresent || s.Error != nil || f.step(t, rtFilm) != step || !exists(f.original) {
		t.Errorf("the source %s, %q; the step %s, before %s; the original there %v", s.State, deref(s.Error), f.step(t, rtFilm), step, exists(f.original))
	}
}

// The call that moves an original hangs, the job gives it up, the title is judged
// anew meanwhile, by another instance or the same, and the call ends after: the file
// it took is put back, whichever it is.
func TestALateMoveTakesNoOriginal(t *testing.T) {
	const theirs = "another film, put here by a person"
	for _, c := range []struct {
		name, grace string
		another     bool   // instance judges it anew
		what        string // changed meanwhile
	}{
		{"trash, another instance, held", "24h", true, "held"},
		{"trash, the same instance, held", "24h", false, "held"},
		{"trash, another instance, the package damaged", "24h", true, "package"},
		{"trash, the same instance, the package damaged", "24h", false, "package"},
		{"no trash, another instance, held", "0", true, "held"},
		{"no trash, another instance, another file at its place", "0", true, "file"},
		{"no trash, the same instance, held", "0", false, "held"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := newWholeFixture(t, nil)
			f.set(t, SettingTrashGrace, c.grace)
			f.quick()
			f.r.limits.idle = 200 * time.Millisecond
			f.recordedBefore(t)
			want := content(t, f.original)
			answers := make(chan struct{})
			came := atStep(t, stepMoving, f.original, func() { <-answers })
			f.passKeeping(t)
			if !came() {
				t.Fatal("it did not come to the move")
			}
			switch c.what {
			case "held":
				f.hold(t, true)
			case "package":
				well(t, os.Remove(filepath.Join(f.versionDir, "hls/v0/seg-00100.m4s")))
			case "file":
				f.hold(t, true)
				well(t, os.Remove(f.original))
				librarytest.Write(t, f.original, []byte(theirs))
				want = theirs
			}
			r := f.r
			if c.another {
				r = f.another(t)
			}
			_, _ = r.Pass(context.Background())
			judged, step := f.source(t, rtSource), f.step(t, rtFilm)
			// the same instance leaves the title alone while its call hangs
			if want := map[bool]string{true: SourcePresent, false: SourceRetiring}[c.another]; judged.State != want {
				t.Errorf("judged anew: the source %s, want %s", judged.State, want)
			}
			close(answers)
			f.overWith(t, rtSource)
			if s := f.source(t, rtSource); c.another && deref(s.Error) != deref(judged.Error) || c.another && f.step(t, rtFilm) != step {
				t.Errorf("the late call said %q, and the retire step %s; want them left as they were judged: %q, %s", deref(s.Error),
					f.step(t, rtFilm), deref(judged.Error), step)
			}
			if !exists(f.original) || content(t, f.original) != want || len(f.trashed(t)) != 0 {
				t.Fatalf("the late call ended: the file there %v, the trash %v", exists(f.original), f.trashed(t))
			}
			days(t, r, 5)
			if s := f.source(t, rtSource); s.State != SourcePresent || content(t, f.original) != want || len(f.trashed(t)) != 0 || f.events(t) != 0 {
				t.Errorf("after five days: the source %s, the trash %v, events %d", s.State, f.trashed(t), f.events(t))
			}
		})
	}
}

// A late call whose title another instance finished meanwhile takes nothing, and
// says nothing of it; what a person put at its place, or beside it, since goes back.
func TestALateMoveOfWhatAnotherFinished(t *testing.T) {
	for _, c := range []struct {
		name string
		late func(f *retireFixture) string // the file whose move is late
		put  bool                          // and another is put there
	}{
		{"nothing there since", func(f *retireFixture) string { return f.original }, false},
		{"another film there since", func(f *retireFixture) string { return f.original }, true},
		{"another subtitle file there since", func(f *retireFixture) string { return f.en }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.quick()
			f.r.limits.idle = 200 * time.Millisecond
			f.recordedBefore(t, "maxAudioChannels")
			answers := make(chan struct{})
			atStep(t, stepMoving, c.late(f), func() { <-answers })
			f.passKeeping(t)
			other := f.another(t)
			if rep, err := other.Pass(context.Background()); err != nil || rep.Originals != 1 {
				t.Fatalf("the other's pass: %+v, %v", rep, err)
			}
			if c.put {
				librarytest.Write(t, c.late(f), []byte("put here by a person"))
			}
			close(answers)
			f.overWith(t, rtSource)
			if s := f.source(t, rtSource); s.State != SourceDeleted || s.Error != nil || len(f.trashed(t)) != 4 {
				t.Errorf("the source %s, %q; the trash %v", s.State, deref(s.Error), f.trashed(t))
			}
			if c.put && (!exists(c.late(f)) || content(t, c.late(f)) != "put here by a person") {
				t.Error("what a person put there is gone")
			}
			if got := f.step(t, rtFilm); got != "done 0 error=- details=lost: more audio channels" {
				t.Errorf("the retire step: %s", got)
			}
		})
	}
}

// A process that dies at any step of a move leaves its file at its place or in the
// trash, or, putting it back, under both names, and the next pass tells which: it
// finishes a title nothing happened to, and puts all of one back that is held.
func TestADeathAtEachStepOfAMove(t *testing.T) {
	all := []string{"Example Film.de.srt", "Example Film.en.srt", "Example Film.mkv", "Example Film.nfo"}
	for _, grace := range []string{"24h", "0"} {
		for _, c := range []struct {
			name, step string
			sidecar    bool // at the step of the subtitle file's move
			place, in  bool // where the original lies after
			state      string
		}{
			{"right before the move", stepMoving, false, true, false, SourceRetiring},
			{"moved, not asked again", stepMoved, false, false, true, SourceRetiring},
			{"asked again, not noted", stepAsked, false, false, true, SourceRetiring},
			{"its subtitle file moved", stepMoved, true, false, true, SourceRetiring},
			{"all moved, not noted", stepSettled, false, false, true, SourceRetiring},
			{"noted, not cleaned up", stepNoted, false, false, true, SourceDeleted},
			{"put back, its other name there", stepLinked, false, true, true, SourceRetiring},
		} {
			for _, held := range []bool{false, true} {
				then := ", nothing after"
				if held {
					then = ", held after"
				}
				t.Run(c.name+then+", grace "+grace, func(t *testing.T) {
					f := newRetireFixture(t)
					f.set(t, SettingTrashGrace, grace)
					f.recordedBefore(t, "maxAudioChannels")
					was, path := content(t, f.original), f.original
					if c.sidecar {
						path = f.en
					}
					if c.step == stepLinked {
						beforeRename := renameFile
						renameFile = func(from, to string) error {
							err := beforeRename(from, to)
							if from == f.original {
								f.touched(t)
							}
							return err
						}
						t.Cleanup(func() { renameFile = beforeRename })
						defer func() { renameFile = beforeRename }()
					}
					f.diesAt(t, c.step, path)
					renameFile = os.Rename
					if s := f.source(t, rtSource); s.State != c.state {
						t.Fatalf("the source: %s, want %s", s.State, c.state)
					}
					if in := slices.Contains(f.trashed(t), "Example Film.mkv"); exists(f.original) != c.place || in != c.in {
						t.Fatalf("the original at its place %v, want %v; in the trash %v, want %v", exists(f.original), c.place, in, c.in)
					}
					f.hold(t, held)
					next := f.another(t)
					rep, err := next.Pass(context.Background())
					if err != nil {
						t.Errorf("the next pass: %v", err)
					}
					if held && c.state != SourceDeleted {
						f.kept(t)
						if content(t, f.original) != was {
							t.Error("the original is another file")
						}
						return
					}
					if (rep.Originals == 1) != (c.state != SourceDeleted) || f.source(t, rtSource).State != SourceDeleted || exists(f.original) {
						t.Errorf("the next pass: %+v; the source %s, the original there %v", rep, f.source(t, rtSource).State, exists(f.original))
					}
					if grace != "0" {
						if got := f.trashed(t); !slices.Equal(got, all) {
							t.Errorf("the trash: %v", got)
						}
					} else if c.state != SourceDeleted && len(f.trashed(t)) != 0 {
						t.Errorf("the trash: %v", f.trashed(t))
					}
					days(t, next, 4)
					if got := f.trashed(t); len(got) != 0 {
						t.Errorf("the trash four days on: %v", got)
					}
				})
			}
		}
	}
}

// The original of a title a stop left in the trash, whose package is damaged since,
// is put back, and its event taken back.
func TestAnOriginalInTheTrashIsAskedForAgain(t *testing.T) {
	for _, damaged := range []bool{true, false} {
		f, _ := newWholeFixture(t, nil)
		f.recordedBefore(t)
		in := filepath.Join(deref(f.source(t, rtSource).TrashPath), filepath.Base(f.original))
		well(t, os.MkdirAll(filepath.Dir(in), 0o775))
		well(t, os.Rename(f.original, in))
		if damaged {
			well(t, os.Remove(filepath.Join(f.versionDir, "hls/v0/seg-00100.m4s")))
		}
		f.passKeeping(t)
		if damaged {
			f.kept(t)
		} else if s := f.source(t, rtSource); s.State != SourceDeleted || !exists(in) {
			t.Errorf("its package whole: the source %s, the original in the trash %v", s.State, exists(in))
		}
	}
}

// The transaction that notes the deletion asks the title once more: nothing kept it
// after its last file was moved.
func TestADeletionIsAskedForAgainAsItIsNoted(t *testing.T) {
	for name, do := range map[string]func(t *testing.T, f *retireFixture){
		"held": func(t *testing.T, f *retireFixture) { f.hold(t, true) },
		"its original in the trash changed": func(t *testing.T, f *retireFixture) {
			when := time.Now().Add(-time.Hour)
			well(t, os.Chtimes(f.inTheTrash(t, "Example Film.mkv"), when, when))
		},
		"its package changed": func(t *testing.T, f *retireFixture) { f.touched(t) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.recordedBefore(t, "maxAudioChannels")
			atStep(t, stepSettled, f.original, func() { do(t, f) })
			if rep := f.passKeeping(t); rep.Originals != 0 {
				t.Errorf("the pass: %+v", rep)
			}
			if s := f.source(t, rtSource); s.State != SourcePresent || !exists(f.original) || f.events(t) != 0 || len(f.trashed(t)) != 0 {
				t.Errorf("the source %s, %q; the original there %v, events %d, the trash %v", s.State, deref(s.Error), exists(f.original),
					f.events(t), f.trashed(t))
			}
		})
	}
}

// One another instance noted as deleted meanwhile, its files in the trash, is that
// one's: it stays there.
func TestAnOriginalNotedByAnotherStaysInTheTrash(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	atStep(t, stepSettled, f.original, func() {
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', arrivalpath = NULL WHERE id = $1`, rtSource)
	})
	f.passKeeping(t)
	if exists(f.original) || len(f.trashed(t)) != 4 {
		t.Errorf("the original at its place %v, the trash %v", exists(f.original), f.trashed(t))
	}
	g, src := goingExtra(t)
	atStep(t, stepSettled, src, func() {
		g.execSQL(t, `UPDATE com_nalet_katalog_itemextras SET sourcepath = NULL, sourcedeletedat = now() WHERE id = $1`, theExtra)
	})
	_, _ = g.r.Pass(context.Background())
	if exists(src) || len(g.trashed(t)) != 1 {
		t.Errorf("the extra's at its place %v, the trash %v", exists(src), g.trashed(t))
	}
}

// Another file put at its place right before the move goes for the original; where the
// process dies then, the next pass tells it from the original, and puts it back.
func TestAnotherFileADeathLeftInTheTrashIsPutBack(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	atMove = func(step, path string) {
		switch {
		case step == stepMoving && path == f.original:
			well(t, os.Remove(f.original))
			librarytest.Write(t, f.original, []byte("put here by a person"))
		case step == stepMoved && path == f.original:
			runtime.Goexit()
		}
	}
	t.Cleanup(func() { atMove = nil })
	f.r.limits.end = 10 * time.Millisecond
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	_, _ = f.r.Pass(ctx)
	atMove = nil
	if exists(f.original) || len(f.trashed(t)) != 1 {
		t.Fatalf("the death: at its place %v, the trash %v", exists(f.original), f.trashed(t))
	}
	_, _ = f.another(t).Pass(context.Background())
	if s := f.source(t, rtSource); s.State != SourcePresent || !exists(f.original) || content(t, f.original) != "put here by a person" ||
		len(f.trashed(t)) != 0 {
		t.Errorf("the next pass: the source %s, %q; at its place %v, the trash %v", s.State, deref(s.Error), exists(f.original), f.trashed(t))
	}
}

// Nothing is put back while the disk of its place is away: no folder is made for it
// on another. It is once the disk is there.
func TestNothingIsPutBackOnADiskThatIsAway(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	f.diesAt(t, stepMoved, f.original)
	f.hold(t, true)
	next := f.another(t)
	well(t, os.Rename(f.p.Arrivals, f.p.Arrivals+".away"))
	_, _ = next.Pass(context.Background())
	if s := f.source(t, rtSource); s.State != SourceRetiring || len(f.trashed(t)) != 1 || exists(f.p.Arrivals) {
		t.Errorf("away: the source %s, the trash %v, the arrivals there %v", s.State, f.trashed(t), exists(f.p.Arrivals))
	}
	well(t, os.Rename(f.p.Arrivals+".away", f.p.Arrivals))
	_, _ = next.Pass(context.Background())
	f.kept(t)
}

// A version's folder is asked again right before it goes: a file put into it since its
// removal was noted stays.
func TestAVersionsFolderIsAskedAgainBeforeItGoes(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	f.set(t, SettingSupersededGrace, "0")
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted' WHERE id = $1`, rtSource)
	put := filepath.Join(f.versionDir, "original.mkv")
	atStep(t, stepRemoving, f.versionDir, func() { librarytest.Write(t, put, []byte("another")) })
	if rep := f.pass(t); rep.Versions != 0 || rep.Failed != 0 || !exists(put) {
		t.Errorf("the pass: %+v; the file there %v", rep, exists(put))
	}
	well(t, os.Remove(put))
	if rep := f.pass(t); rep.Versions != 1 || exists(f.versionDir) {
		t.Errorf("once it is gone: %+v; the folder there %v", rep, exists(f.versionDir))
	}
}

// Where another file lies at its place by the time an original is to be put back,
// nothing is overwritten: it stays in the trash under its source, its row says so,
// and nothing deletes it. Once the other file is gone it is put back.
func TestAnOriginalWhosePlaceIsTakenStaysInTheTrash(t *testing.T) {
	const theirs = "another film, put here by a person"
	f := newRetireFixture(t)
	f.r.limits.rest = 0
	f.recordedBefore(t, "maxAudioChannels")
	was := content(t, f.original)
	atStep(t, stepMoved, f.original, func() {
		librarytest.Write(t, f.original, []byte(theirs))
		f.touched(t)
	})
	f.passKeeping(t)
	if said := f.r.said["aside:"+rtSource]; !strings.Contains(said, "at its place: another file") {
		t.Errorf("the log says %q", said)
	}
	days(t, f.r, 6)
	s, in := f.source(t, rtSource), f.inTheTrash(t, "Example Film.mkv")
	if content(t, f.original) != theirs || content(t, in) != was || deref(s.TrashPath) != filepath.Dir(in) {
		t.Fatalf("at its place %q, in the trash %q, noted in %q", content(t, f.original), in, deref(s.TrashPath))
	}
	if s.State != SourceRetiring || !strings.Contains(deref(s.Error), "original in the trash: "+in+"; at its place: another file") {
		t.Errorf("the source: %s, %q", s.State, deref(s.Error))
	}
	well(t, os.Remove(f.original))
	f.hold(t, true)
	f.pass(t)
	f.kept(t)
	if content(t, f.original) != was {
		t.Error("what is put back is another file")
	}
}

// Where the trash is on another filesystem an original goes to a folder beside it,
// which the trash names, and by which it is put back, or purged.
func TestATrashOnAnotherFilesystem(t *testing.T) {
	other := func(t *testing.T, f *retireFixture) string {
		trash := filepath.Join(f.p.Work, WorkTrash)
		renameFile = func(from, to string) error {
			if Within(trash, to) != Within(trash, from) {
				return syscall.EXDEV
			}
			return os.Rename(from, to)
		}
		t.Cleanup(func() { renameFile = os.Rename })
		return filepath.Join(f.folder, "."+rtSource+".trash")
	}
	t.Run("a grace of 0", func(t *testing.T) {
		f := newRetireFixture(t)
		beside := other(t, f)
		f.set(t, SettingTrashGrace, "0")
		moved := ""
		atStep(t, stepMoved, f.original, func() { moved = strings.Join(files(t, beside), " ") })
		if rep := f.pass(t); rep.Originals != 1 || exists(f.folder) || len(f.trashed(t)) != 0 {
			t.Errorf("the pass: %+v; left: %v, the trash %v", rep, files(t, f.folder), f.trashed(t))
		}
		if !strings.HasSuffix(moved, "/Example Film.mkv") {
			t.Errorf("beside it, before it was noted: %q", moved)
		}
	})
	t.Run("a day's grace", func(t *testing.T) {
		f := newRetireFixture(t)
		beside := other(t, f)
		if rep := f.pass(t); rep.Originals != 1 || len(files(t, beside)) != 4 || exists(f.original) {
			t.Errorf("the pass: %+v; beside it %v", rep, files(t, beside))
		}
		days(t, f.r, 4)
		if exists(f.folder) || len(f.trashed(t)) != 0 {
			t.Errorf("four days on: left %v, the trash %v", files(t, f.folder), f.trashed(t))
		}
	})
	t.Run("put back", func(t *testing.T) {
		f := newRetireFixture(t)
		beside := other(t, f)
		atStep(t, stepMoved, f.original, func() { f.touched(t) })
		f.passKeeping(t)
		f.kept(t)
		if exists(beside) {
			t.Error("the folder beside it is there")
		}
	})
	t.Run("a death, then held", func(t *testing.T) {
		f := newRetireFixture(t)
		beside := other(t, f)
		f.recordedBefore(t, "maxAudioChannels")
		f.diesAt(t, stepMoved, f.original)
		if len(files(t, beside)) != 1 {
			t.Fatalf("beside it: %v", files(t, beside))
		}
		f.hold(t, true)
		_, _ = f.another(t).Pass(context.Background())
		f.kept(t)
	})
}

// An original in the trash whose retirement was called off is put back, whoever
// moved it having died: whatever the policy is.
func TestAStrayOriginalIsPutBack(t *testing.T) {
	t.Run("claimed still, its event taken back", func(t *testing.T) {
		f := newRetireFixture(t)
		rt := f.claimed(t)
		in := filepath.Join(f.p.TrashDir(*rt.src.RetireEventAt, rtSource), "moving-01234567", filepath.Base(f.original))
		well(t, os.MkdirAll(filepath.Dir(in), 0o775))
		well(t, os.Rename(f.original, in))
		steps := stepsOf(t, f.original, func() {})
		rep := f.pass(t)
		// back first, then looked at from the start
		if want := []string{stepLinked, stepMoving, stepMoved, stepAsked, stepSettled, stepNoted}; rep.Originals != 1 ||
			!slices.Equal(steps(), want) {
			t.Errorf("the pass: %+v; it came to %q", rep, steps())
		}
	})
	stray := func(t *testing.T, f *retireFixture, day time.Time) string {
		in := filepath.Join(f.p.TrashDir(day, rtSource), "moving-01234567", filepath.Base(f.original))
		well(t, os.MkdirAll(filepath.Dir(in), 0o775))
		well(t, os.Rename(f.original, in))
		return in
	}
	t.Run("its place free", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		stray(t, f, time.Now().Add(-240*time.Hour))
		f.pass(t)
		f.kept(t)
	})
	t.Run("its place taken", func(t *testing.T) {
		f := newRetireFixture(t)
		f.set(t, SettingOriginals, OriginalsKeep)
		in := stray(t, f, time.Now().Add(-240*time.Hour))
		librarytest.Write(t, f.original, []byte("another"))
		for range 2 {
			f.pass(t)
		}
		s := f.source(t, rtSource)
		if !exists(in) || content(t, f.original) != "another" || deref(s.TrashPath) != filepath.Dir(in) ||
			deref(s.Error) != "original in the trash: "+in+"; at its place: another file" {
			t.Errorf("in the trash %v; the source's trash %q, %q", exists(in), deref(s.TrashPath), deref(s.Error))
		}
	})
}

// The trash is purged of what is noted as deleted alone, and once its grace is over
// after it was moved, whatever day its folder has.
func TestThePurgeTakesWhatIsNotedDeletedAlone(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	f.set(t, SettingOriginals, OriginalsKeep)
	set := f.settings(t)
	now := time.Now().UTC()
	old := now.Add(-120 * time.Hour)
	gone := f.inTrash(t, "gone", old, old)
	// it names a folder that is not its own beside an original
	librarytest.Write(t, filepath.Join(gone, besideMark), []byte(f.folder+"\n"))
	well(t, os.Chtimes(gone, old, old))
	late := f.inTrash(t, "late", old, now.Add(-23*time.Hour))
	inside := f.inTrash(t, "inside", old, old)
	librarytest.Write(t, filepath.Join(inside, "moving-01234567", "file"), []byte("x"))
	well(t, os.Chtimes(filepath.Join(inside, "moving-01234567"), now, now))
	well(t, os.Chtimes(inside, old, old))
	kept := []string{late, inside, f.folder}
	for _, state := range []string{SourcePresent, SourceRetiring, SourceSuperseded} {
		dir := f.inTrash(t, "a-"+state, old, old)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = $2 WHERE id = $1`, "a-"+state, state)
		kept = append(kept, dir)
	}
	nobodys := f.p.TrashDir(old, "nobody")
	extra := f.p.ExtraTrashDir(old, "e3e3e3e3-0000-4000-8000-000000000003")
	anExtra(t, f, "e3e3e3e3-0000-4000-8000-000000000003")
	for dir, b := range map[string][]byte{nobodys: []byte("x"), extra: bytes.Repeat([]byte("e3e3e3e3-0000-4000-8000-000000000003"), 5000)} {
		librarytest.Write(t, filepath.Join(dir, "file"), b)
		well(t, os.Chtimes(dir, old, old))
		kept = append(kept, dir)
	}
	well(t, os.MkdirAll(filepath.Join(f.p.TrashDir(old, "empty"), "moving-01234567"), 0o775))
	if n, err := f.r.purge(ctx, f.p, set, now); err != nil || n != 0 {
		t.Errorf("the purge: %d, %v", n, err)
	}
	for _, dir := range kept {
		if !exists(dir) || len(files(t, dir)) == 0 {
			t.Errorf("%s is gone", dir)
		}
	}
	if exists(gone) || exists(f.p.TrashDir(old, "empty")) {
		t.Errorf("the deleted one there %v, the empty one %v", exists(gone), exists(f.p.TrashDir(old, "empty")))
	}
	// an hour on, the late one's day is over, and the extra's is noted
	f.execSQL(t, `UPDATE com_nalet_katalog_itemextras SET sourcepath = NULL, sourcedeletedat = now() - interval '5 days'`)
	if _, err := f.r.purge(ctx, f.p, set, now.Add(2*time.Hour)); err != nil || exists(late) || exists(extra) || !exists(inside) {
		t.Errorf("two hours on: %v; the late one there %v, the extra's %v, the one moved now %v", err, exists(late), exists(extra), exists(inside))
	}
}

// An original whose retirement went on days after its event has its whole grace in
// the trash from its move on.
func TestAnOriginalMovedLateHasItsWholeGrace(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	f.r.now = func() time.Time { return time.Now().Add(96 * time.Hour) }
	f.pass(t) // the share's clock is four days behind the job's: when it was noted counts too
	if got := f.trashed(t); len(got) != 4 {
		t.Errorf("right after its move: the trash %v", got)
	}
	f.r.now = func() time.Time { return time.Now().Add(121 * time.Hour) }
	f.pass(t)
	if got := f.trashed(t); len(got) != 0 {
		t.Errorf("its grace over: the trash %v", got)
	}
}

// An original that is gone, its folder left empty or pruned, is noted as deleted; one
// of which that can't be told, the arrivals empty, is kept in the catalog a day after
// its claim, saying why. No title is retiring for ever.
func TestNoTitleIsRetiringForEver(t *testing.T) {
	gone := func(t *testing.T, f *retireFixture) {
		for _, path := range []string{f.original, f.en, f.de, f.nfo} {
			well(t, os.Remove(path))
		}
	}
	for _, c := range []struct {
		name  string
		other bool // another title in the arrivals
		do    func(t *testing.T, f *retireFixture)
		state string // at once, and a day on
		later string
	}{
		{"its folder empty", true, gone, SourceDeleted, SourceDeleted},
		{"its folder empty, alone in the arrivals", false, gone, SourceDeleted, SourceDeleted},
		{"its folder pruned", true, func(t *testing.T, f *retireFixture) { well(t, os.RemoveAll(f.folder)) }, SourceDeleted, SourceDeleted},
		{"the arrivals empty", false, func(t *testing.T, f *retireFixture) { well(t, os.RemoveAll(f.folder)) }, SourceRetiring, SourcePresent},
		{"its version not in the catalog", true, func(t *testing.T, f *retireFixture) {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET id = 'another' WHERE id = $1`, rtVersion)
		}, SourcePresent, SourcePresent},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.r.limits.rest = 0
			if c.other {
				librarytest.Write(t, filepath.Join(f.p.Arrivals, "Another Film (2021)", "Another Film.mkv"), []byte("another"))
			}
			f.recordedBefore(t, "maxAudioChannels")
			c.do(t, f)
			f.passKeeping(t)
			if s := f.source(t, rtSource); s.State != c.state {
				t.Errorf("at once: %s, %q; want %s", s.State, deref(s.Error), c.state)
			}
			f.r.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
			f.passKeeping(t)
			s := f.source(t, rtSource)
			if s.State != c.later || c.later == SourcePresent && (s.Error == nil || f.events(t) != 0) {
				t.Errorf("a day on: %s, %q, events %d; want %s", s.State, deref(s.Error), f.events(t), c.later)
			}
		})
	}
}

// A part of the package that could not be looked at before it was read keeps the
// original: nothing would see it change since.
func TestAPackageThatCouldNotBeLookedAtKeepsItsOriginal(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("nothing is kept from root")
	}
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	part := filepath.Join(f.versionDir, "hls/v0")
	well(t, os.Chmod(part, 0))
	open := func() { _ = os.Chmod(part, 0o775) }
	t.Cleanup(open)
	disk := askDisk
	askDisk = func(ctx context.Context, original, record, dir string, pkg Doc) diskProblems {
		open() // there again by the time it is read
		return disk(ctx, original, record, dir, pkg)
	}
	t.Cleanup(func() { askDisk = disk })
	f.passKeeping(t)
	f.kept(t)
	if said := deref(f.source(t, rtSource).Error); !strings.HasSuffix(said, " stays: package on the disk: not whole") {
		t.Errorf("kept for %q", said)
	}
}

// goingExtra is a fixture whose one extra's original the gate lets go, and the file.
func goingExtra(t *testing.T) (*retireFixture, string) {
	t.Helper()
	f := newRetireFixture(t)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted'`)
	f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
	return f, anExtra(t, f, theExtra)
}

const theExtra = "e3e3e3e3-0000-4000-8000-000000000003"

// extraNoted says whether the extra's original is noted as deleted.
func (f *retireFixture) extraNoted(t *testing.T) bool {
	t.Helper()
	return countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE id = $1 AND sourcepath IS NULL
		AND sourcedeletedat IS NOT NULL`, theExtra) == 1
}

// An extra's original that a slow or a late call moved is put back the same way.
func TestALateMoveTakesNoExtrasOriginal(t *testing.T) {
	for _, grace := range []string{"24h", "0"} {
		for _, late := range []bool{false, true} {
			for name, do := range map[string]func(t *testing.T, f *retireFixture, src string){
				"held": func(t *testing.T, f *retireFixture, _ string) { f.hold(t, true) },
				"the policy keeps originals": func(t *testing.T, f *retireFixture, _ string) {
					f.set(t, SettingOriginals, OriginalsKeep)
				},
				"its package gone": func(t *testing.T, f *retireFixture, _ string) {
					well(t, os.Remove(filepath.Join(ExtraDir(f.itemDir, theExtra), PackageFile)))
				},
				"another file at its place": func(t *testing.T, f *retireFixture, src string) {
					well(t, os.Remove(src))
					librarytest.Write(t, src, []byte("another trailer"))
				},
			} {
				t.Run(name+map[bool]string{false: ", slow", true: ", late"}[late]+", grace "+grace, func(t *testing.T) {
					f, src := goingExtra(t)
					f.set(t, SettingTrashGrace, grace)
					f.quick()
					f.r.limits.idle = 200 * time.Millisecond
					answers := make(chan struct{})
					steps := stepsOf(t, src, func() {
						if late {
							<-answers
							return
						}
						time.Sleep(600 * time.Millisecond)
						do(t, f, src)
					})
					_, _ = f.r.Pass(context.Background())
					if late && name == "another file at its place" { // its original noted by another instance
						if rep, err := f.another(t).Pass(context.Background()); err != nil || rep.Extras != 1 {
							t.Fatalf("the other's pass: %+v, %v", rep, err)
						}
						librarytest.Write(t, src, []byte("not the original"))
					}
					if late {
						do(t, f, src)
						close(answers)
						f.overWith(t, "extra:"+theExtra)
					}
					want, trashed, noted := string(bytes.Repeat([]byte(theExtra), 5000)), 0, false
					if name == "another file at its place" {
						want, noted = "another trailer", late
						if late && grace != "0" {
							trashed = 1 // the original, by the other instance
						}
					}
					if !exists(src) || content(t, src) != want || len(f.trashed(t)) != trashed || f.extraNoted(t) != noted {
						t.Errorf("the file there %v, the trash %v, noted %v", exists(src), f.trashed(t), f.extraNoted(t))
					}
					if !noted && slices.Contains(steps(), stepAsked) {
						t.Errorf("it came to %q: nobody said that it goes", steps())
					}
				})
			}
		}
	}
}

// A death at any step of the move of an extra's original, and what the next pass
// does.
func TestADeathAtEachStepOfAnExtrasMove(t *testing.T) {
	for _, grace := range []string{"24h", "0"} {
		for _, c := range []struct {
			step             string
			place, in, noted bool
		}{
			{stepMoving, true, false, false},
			{stepMoved, false, true, false},
			{stepAsked, false, true, false},
			{stepSettled, false, true, false},
			{stepNoted, false, true, true},
			{stepLinked, true, true, false},
		} {
			for _, held := range []bool{false, true} {
				t.Run(c.step+map[bool]string{false: "", true: ", held after"}[held]+", grace "+grace, func(t *testing.T) {
					f, src := goingExtra(t)
					f.set(t, SettingTrashGrace, grace)
					complete := filepath.Join(ExtraDir(f.itemDir, theExtra), PackageFile)
					record := content(t, complete)
					if c.step == stepLinked {
						renameFile = func(from, to string) error {
							if from == src {
								well(t, os.Remove(complete))
							}
							return os.Rename(from, to)
						}
						t.Cleanup(func() { renameFile = os.Rename })
					}
					f.diesAt(t, c.step, src)
					renameFile = os.Rename
					librarytest.Write(t, complete, []byte(record))
					if in := len(f.trashed(t)) == 1; exists(src) != c.place || in != c.in || f.extraNoted(t) != c.noted {
						t.Fatalf("at its place %v, in the trash %v, noted %v", exists(src), in, f.extraNoted(t))
					}
					f.hold(t, held)
					next := f.another(t)
					if _, err := next.Pass(context.Background()); err != nil {
						t.Errorf("the next pass: %v", err)
					}
					if held && !c.noted {
						if !exists(src) || len(f.trashed(t)) != 0 || f.extraNoted(t) {
							t.Errorf("held: at its place %v, the trash %v, noted %v", exists(src), f.trashed(t), f.extraNoted(t))
						}
						return
					}
					if exists(src) || !f.extraNoted(t) || grace != "0" && len(f.trashed(t)) != 1 {
						t.Errorf("at its place %v, the trash %v, noted %v", exists(src), f.trashed(t), f.extraNoted(t))
					}
					days(t, next, 4)
					if got := f.trashed(t); len(got) != 0 {
						t.Errorf("the trash four days on: %v", got)
					}
				})
			}
		}
	}
}

// The transaction that notes an extra's original as deleted asks once more, and one
// that is gone, its folder left empty, is noted.
func TestAnExtrasDeletionIsAskedForAgainAsItIsNoted(t *testing.T) {
	for name, do := range map[string]func(t *testing.T, f *retireFixture){
		"held": func(t *testing.T, f *retireFixture) { f.hold(t, true) },
		"its package gone": func(t *testing.T, f *retireFixture) {
			well(t, os.Remove(filepath.Join(ExtraDir(f.itemDir, theExtra), PackageFile)))
		},
		"its original in the trash changed": func(t *testing.T, f *retireFixture) {
			when := time.Now().Add(-time.Hour)
			well(t, os.Chtimes(f.inTheTrash(t, "Trailer.mkv"), when, when))
		},
	} {
		f, src := goingExtra(t)
		atStep(t, stepSettled, src, func() { do(t, f) })
		if rep, err := f.r.Pass(context.Background()); err == nil || rep.Extras != 0 || !exists(src) || f.extraNoted(t) || len(f.trashed(t)) != 0 {
			t.Errorf("%s: the pass: %+v, %v; the original there %v", name, rep, err, exists(src))
		}
	}

	g, src := goingExtra(t)
	well(t, os.Remove(src))
	if rep := g.pass(t); rep.Extras != 1 || !g.extraNoted(t) {
		t.Errorf("one that is gone: %+v", rep)
	}
}
