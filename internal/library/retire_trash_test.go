package library

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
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
	renameFile, linkFile, renameNew = across(os.Rename), across(os.Link), across(renameOverNothing)
	t.Cleanup(func() { renameFile, linkFile, renameNew = os.Rename, os.Link, renameOverNothing })
}

// inOtherMove puts a file with the content b into the folder of the trash that has the
// file at in, as a move of its own does.
func inOtherMove(t *testing.T, in, move, name, b string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(filepath.Dir(in)), movingPrefix+move, name)
	librarytest.Write(t, path, []byte(b))
	return path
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

// An original found nowhere is noted as deleted without a folder in the trash, and
// nothing that turns up there after is purged for it: nobody can tell that it went.
// So with an extra's.
func TestWhatIsNowhereIsNotPurgedLater(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	was := content(t, f.original)
	in := filepath.Join(deref(f.source(t, rtSource).TrashPath), "moving-01234567", "Example Film.mkv")
	well(t, os.MkdirAll(filepath.Dir(in), 0o775))
	well(t, os.Rename(f.original, in)) // and its row says nothing of it
	back := away(t, filepath.Join(f.p.Work, WorkTrash), false)
	if rep := f.pass(t); rep.Originals != 1 {
		t.Fatalf("the pass: %+v", rep)
	}
	if s := f.source(t, rtSource); s.State != SourceDeleted || s.TrashPath != nil {
		t.Errorf("the source: %s, its trash %q", s.State, deref(s.TrashPath))
	}
	back()
	days(t, f.r, 6)
	if !exists(in) || content(t, in) != was {
		t.Error("the original is purged")
	}
	if said := f.r.said["trash:"+filepath.Dir(filepath.Dir(in))]; !strings.Contains(said, in+": the original, not there when its deletion was noted") {
		t.Errorf("the log says %q", said)
	}

	g, src := goingExtra(t)
	in = filepath.Join(g.p.ExtraTrashDir(time.Now(), theExtra), "moving-01234567", "Trailer.mkv")
	well(t, os.MkdirAll(filepath.Dir(in), 0o775))
	well(t, os.Rename(src, in))
	back = away(t, filepath.Join(g.p.Work, WorkTrash), false)
	// not looked for: the trash is away as its strays are put back
	if rep := g.pass(t); rep.Extras != 1 || !g.extraNoted(t) {
		t.Fatalf("the extra's: %+v", rep)
	}
	back()
	days(t, g.r, 6)
	if !exists(in) {
		t.Error("the extra's original is purged")
	}
}

// The purge takes the original as it was recorded, and the files its record has a copy
// of. Any other file of its folder stays, and the log names it: one of its name a late
// call took, and one of which nothing is recorded.
func TestThePurgeComparesEachFile(t *testing.T) {
	const theirs = "another film, put here by a person"
	t.Run("an original", func(t *testing.T) {
		f := newRetireFixture(t)
		was := content(t, f.original)
		f.pass(t)
		in := f.inTheTrash(t, "Example Film.mkv")
		// the last two of the size recorded
		want := []string{
			inOtherMove(t, in, "0000000a", "Example Film.mkv", theirs),
			inOtherMove(t, in, "0000000b", "Example Film.mkv", strings.Repeat("x", len(was))),
			inOtherMove(t, in, "0000000c", "Example Film.en.srt", "1\n00:00:01,000 --> 00:00:02,000\nAdieu\n"),
		}
		days(t, f.r, 6)
		for _, path := range want {
			if !exists(path) {
				t.Errorf("%s is purged", path)
			}
			if said := f.r.said["trash:"+filepath.Dir(filepath.Dir(in))]; !strings.Contains(said, path+": neither the original as recorded") {
				t.Errorf("the log says %q; want it to name %s", said, path)
			}
		}
		if got := f.trashed(t); len(got) != 3 {
			t.Errorf("the trash: %v; want theirs alone", got)
		}
	})
	t.Run("an original of which nothing is recorded", func(t *testing.T) {
		f := newRetireFixture(t)
		f.pass(t)
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET qh1 = NULL WHERE id = $1`, rtSource)
		days(t, f.r, 6)
		if got := f.trashed(t); !slices.Equal(got, []string{"Example Film.mkv"}) {
			t.Errorf("the trash: %v", got)
		}
	})
	t.Run("an extra's", func(t *testing.T) {
		f, src := goingExtra(t)
		f.pass(t)
		if exists(src) || len(f.trashed(t)) != 1 {
			t.Fatalf("at its place %v, the trash %v", exists(src), f.trashed(t))
		}
		in := f.inTheTrash(t, "Trailer.mkv")
		their := inOtherMove(t, in, "0000000a", "Trailer.mkv", theirs)
		days(t, f.r, 6)
		if exists(in) || !exists(their) {
			t.Errorf("the extra's there %v, theirs %v", exists(in), exists(their))
		}
	})
}

// A superseded version's folder that holds a file its checksums do not list is not
// deleted, and the log names the file.
func TestAVersionsFolderWithAnotherFileStays(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	f.set(t, SettingSupersededGrace, "0")
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted' WHERE id = $1`, rtSource)
	put := filepath.Join(f.versionDir, "hls", "v0", "notes.txt")
	librarytest.Write(t, put, []byte("another"))
	if rep := f.pass(t); rep.Versions != 0 || rep.Failed != 0 || !exists(put) || !exists(filepath.Join(f.versionDir, PackageFile)) {
		t.Errorf("the pass: %+v; the file there %v", rep, exists(put))
	}
	if said := f.r.said["version:"+rtVersion]; !strings.Contains(said, "(hls/v0/notes.txt)") {
		t.Errorf("the log says %q", said)
	}
	well(t, os.Remove(put))
	// put there once its removal is noted
	atStep(t, stepRemoving, f.versionDir, func() { librarytest.Write(t, put, []byte("another")) })
	if rep := f.pass(t); rep.Versions != 0 || !exists(put) {
		t.Errorf("one put there meanwhile: %+v; the file there %v", rep, exists(put))
	}
	well(t, os.Remove(put))
	if rep := f.pass(t); rep.Versions != 1 || exists(f.versionDir) {
		t.Errorf("once it is gone: %+v; the folder there %v", rep, exists(f.versionDir))
	}
}

// Only the title's own folder may be empty where its original is taken for gone: one
// above it that is empty may be a share that is not mounted.
func TestAnEmptyFolderAboveTheTitlesIsNoSignOfADeletion(t *testing.T) {
	for _, own := range []bool{false, true} {
		f := newRetireFixture(t)
		librarytest.Write(t, filepath.Join(f.p.Arrivals, "Another Film (2021)", "Another Film.mkv"), []byte("another"))
		share := filepath.Join(f.p.Arrivals, "share")
		to := filepath.Join(share, filepath.Base(f.folder))
		well(t, os.MkdirAll(share, 0o775))
		well(t, os.Rename(f.folder, to))
		for _, col := range [][2]string{{"itemsources", "arrivalpath"}, {"playbackassets", "path"}, {"subtitleassets", "path"}} {
			f.execSQL(t, `UPDATE com_nalet_katalog_`+col[0]+` SET `+col[1]+` = replace(`+col[1]+`, $1, $2)`, f.folder, to)
		}
		f.original, f.folder = filepath.Join(to, filepath.Base(f.original)), to
		f.recordedBefore(t, "maxAudioChannels")
		well(t, os.RemoveAll(to))
		if own { // the title's own, left empty by the file that went
			well(t, os.MkdirAll(to, 0o775))
		}
		f.passKeeping(t)
		s := f.source(t, rtSource)
		if own && s.State != SourceDeleted {
			t.Errorf("its own folder empty: %s, %q", s.State, deref(s.Error))
		}
		if !own && (s.State != SourceRetiring || !strings.Contains(deref(s.Error), share)) {
			t.Errorf("the folder above it empty: %s, %q", s.State, deref(s.Error))
		}
	}
}

// Where the trash is on another filesystem, the folder beside an original is named in
// the trash as long as the disk it lies on is away, and the purge leaves all of it: a
// film in it is put back, or purged, once the disk is there.
func TestTheFolderBesideAnOriginalIsNotForgotten(t *testing.T) {
	for _, empty := range []bool{false, true} {
		for _, deleted := range []bool{false, true} {
			t.Run(map[bool]string{false: "stopped, held", true: "deleted"}[deleted]+map[bool]string{false: ", away", true: ", mounted empty"}[empty], func(t *testing.T) {
				f := newRetireFixture(t)
				f.recordedBefore(t, "maxAudioChannels")
				otherDisk(t, f.p)
				was := content(t, f.original)
				if deleted {
					f.pass(t)
				} else {
					f.diesAt(t, stepMoved, f.original)
					f.hold(t, true)
				}
				mark := f.inTheTrash(t, besideMark)
				if !exists(mark) || exists(f.original) {
					t.Fatalf("the trash %v, the original at its place %v", f.trashed(t), exists(f.original))
				}
				back := away(t, f.p.Arrivals, empty)
				next := f.another(t)
				days(t, next, 5)
				if !exists(mark) {
					t.Error("the folder beside it is forgotten")
				}
				if said := next.said["trash:"+filepath.Dir(mark)]; deleted && !strings.Contains(said, "its files lie in "+filepath.Join(f.folder, besideName(rtSource))) {
					t.Errorf("the log says %q", said)
				}
				back()
				days(t, next, 6)
				if deleted {
					if exists(f.folder) || len(f.trashed(t)) != 0 {
						t.Errorf("there again: left %v, the trash %v", files(t, f.folder), f.trashed(t))
					}
					return
				}
				f.kept(t)
				if content(t, f.original) != was || exists(filepath.Join(f.folder, besideName(rtSource))) {
					t.Error("another file is put back, or the folder beside it is there")
				}
			})
		}
	}
}

// A share that gives no hard links, and has no rename that overwrites nothing, has
// nothing put back by any other, which could overwrite a file that comes there
// meanwhile: the original stays in the trash, the pass and the row name it, and nothing
// purges it.
func TestNothingIsPutBackByARename(t *testing.T) {
	const theirs = "another film, put here by a person"
	noLinks := func(t *testing.T, f *retireFixture) {
		linkFile = func(string, string) error { return syscall.ENOTSUP }
		renameNew = func(string, string) error { return syscall.EINVAL }
		renameFile = func(from, to string) error {
			if to == f.original { // comes there right before the rename
				librarytest.Write(t, to, []byte(theirs))
			}
			return os.Rename(from, to)
		}
		t.Cleanup(func() { linkFile, renameFile, renameNew = os.Link, os.Rename, renameOverNothing })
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

// A file system's own files in the folder of a move are no reason to keep it.
func TestAFolderOfAMoveWithDroppingsGoes(t *testing.T) {
	f := newRetireFixture(t)
	f.pass(t)
	in := f.inTheTrash(t, "Example Film.mkv")
	librarytest.Write(t, filepath.Join(filepath.Dir(in), ".DS_Store"), bytes.Repeat([]byte("x"), 10))
	days(t, f.r, 6)
	if got := f.trashed(t); len(got) != 0 {
		t.Errorf("the trash: %v", got)
	}
}
