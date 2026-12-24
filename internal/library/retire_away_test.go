package library

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
)

// setAside renames the folder at path away, as a share that is not mounted takes
// it, and answers what puts it back.
func setAside(t *testing.T, path string) func() {
	t.Helper()
	if err := os.Rename(path, path+".away"); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		_ = os.Remove(path)
		if err := os.Rename(path+".away", path); err != nil {
			t.Fatal(err)
		}
	}
}

// An original whose deletion is recorded and whose disk is away is not noted as
// deleted: its retirement waits, saying so, and goes on once the disk is there.
func TestAnOriginalWhoseDiskIsAwayIsNotNotedDeleted(t *testing.T) {
	// emptied leaves the folder at path empty, as a mount point is
	emptied := func(t *testing.T, path string) func() {
		back := setAside(t, path)
		if err := os.Mkdir(path, 0o775); err != nil {
			t.Fatal(err)
		}
		return back
	}
	for _, c := range []struct {
		name string
		away func(t *testing.T, f *retireFixture) func()
	}{
		{"the arrivals away", func(t *testing.T, f *retireFixture) func() { return setAside(t, f.p.Arrivals) }},
		{"the arrivals empty", func(t *testing.T, f *retireFixture) func() { return emptied(t, f.p.Arrivals) }},
		{"the title's folder empty, another file of the catalog in it", func(t *testing.T, f *retireFixture) func() {
			librarytest.Write(t, filepath.Join(f.p.Arrivals, "Another Film (2021)", "Another Film.mkv"), []byte("another"))
			f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
				VALUES ('another', $1, 'Another Cut.mkv', $2, 1, 'present')`, rtFilm, filepath.Join(f.folder, "Another Cut.mkv"))
			return emptied(t, f.folder)
		}},
		{"the title's folder can't be read", func(t *testing.T, f *retireFixture) func() {
			if err := os.Chmod(f.folder, 0); err != nil {
				t.Fatal(err)
			}
			back := func() { _ = os.Chmod(f.folder, 0o775) }
			t.Cleanup(back)
			if _, err := os.Lstat(f.original); err == nil {
				t.Skip("this user reads every folder")
			}
			return back
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRetireFixture(t)
			f.r.limits.rest = 0 // asked again at once
			f.recordedBefore(t, "maxAudioChannels")
			back := c.away(t, f)
			for range 2 {
				if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 {
					t.Errorf("the pass: %+v", rep)
				}
				s := f.source(t, rtSource)
				if s.State != SourceRetiring || s.DeletedAt != nil || !strings.HasPrefix(deref(s.Error), "disk of ") ||
					!strings.HasSuffix(deref(s.Error), "; asked again later") {
					t.Errorf("the source: %s, %q; want it retiring still, its disk not ready", s.State, deref(s.Error))
				}
				if n := len(f.originalDeletedEvents(t)); n != 1 {
					t.Errorf("events: %d; want the one recorded", n)
				}
				if got := f.step(t, rtFilm); !strings.HasPrefix(got, "pending 0 error=- details=disk of ") {
					t.Errorf("the retire step: %s", got)
				}
			}
			back()
			if rep := f.pass(t); rep.Originals != 1 || exists(f.original) {
				t.Errorf("the disk there again: %+v; the original there %v", rep, exists(f.original))
			}
		})
	}
}

// An original that is certainly not where it was, its folder and its disk there,
// is noted as deleted; not while a step of its title is at work, which may have
// moved it.
func TestAnOriginalThatIsCertainlyGoneIsNotedDeleted(t *testing.T) {
	f := newRetireFixture(t)
	f.r.limits.rest = 0
	f.recordedBefore(t, "maxAudioChannels")
	if err := os.Remove(f.original); err != nil {
		t.Fatal(err)
	}
	steps := processing.New(f.st.Pool())
	if err := steps.Upsert(t.Context(), rtFilm, "transcode", processing.StatusInProgress, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rep := f.passKeeping(t); rep.Originals != 0 {
		t.Errorf("the pass while a step is at work: %+v", rep)
	}
	if s := f.source(t, rtSource); s.State != SourceRetiring || !strings.Contains(deref(s.Error), "not there, its title at work") {
		t.Errorf("the source: %s, %q", s.State, deref(s.Error))
	}
	if err := steps.Upsert(t.Context(), rtFilm, "transcode", processing.StatusDone, nil, nil); err != nil {
		t.Fatal(err)
	}
	if rep := f.pass(t); rep.Originals != 1 || f.source(t, rtSource).State != SourceDeleted {
		t.Errorf("the pass: %+v; the source %s", rep, f.source(t, rtSource).State)
	}
}

// One moved into the trash by a retirement a stop interrupted is noted as deleted
// though nothing is left where it was.
func TestAnOriginalInTheTrashIsNotedDeletedWhateverIsLeft(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	s := f.source(t, rtSource)
	in := filepath.Join(deref(s.TrashPath), filepath.Base(f.original))
	if err := os.MkdirAll(filepath.Dir(in), 0o775); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.original, in); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(f.folder); err != nil { // the arrivals empty now
		t.Fatal(err)
	}
	if rep := f.pass(t); rep.Originals != 1 || f.source(t, rtSource).State != SourceDeleted {
		t.Errorf("the pass: %+v; the source %s, %q", rep, f.source(t, rtSource).State, deref(f.source(t, rtSource).Error))
	}
}

// Another file of its name in the trash is not the original.
func TestAFileOfAnotherSizeInTheTrashIsNotTheOriginal(t *testing.T) {
	f := newRetireFixture(t)
	f.recordedBefore(t, "maxAudioChannels")
	librarytest.Write(t, filepath.Join(deref(f.source(t, rtSource).TrashPath), filepath.Base(f.original)), []byte("part of it"))
	setAside(t, f.p.Arrivals)
	if rep := f.passKeeping(t); rep.Originals != 0 || f.source(t, rtSource).State != SourceRetiring {
		t.Errorf("the pass: %+v; the source %s", rep, f.source(t, rtSource).State)
	}
	if said := deref(f.source(t, rtSource).Error); !strings.HasPrefix(said, "disk of ") {
		t.Errorf("the source says %q; want its disk away", said)
	}
}

// A folder that can't be read any more once everything was asked is no answer about
// the original in it: its event stays, and the next pass goes on.
func TestAnOriginalWhoseFolderCannotBeReadRightBeforeItGoesWaits(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("this user reads every folder")
	}
	f := newRetireFixture(t)
	f.r.limits.rest = 0
	t.Cleanup(func() { _ = os.Chmod(f.folder, 0o775) })
	inDeletion(t, whileRead, func() {
		if err := os.Chmod(f.folder, 0); err != nil {
			t.Error(err)
		}
	})
	if rep := f.passKeeping(t); rep.Originals != 0 {
		t.Errorf("the pass: %+v", rep)
	}
	s := f.source(t, rtSource)
	if s.State != SourceRetiring || !strings.HasPrefix(deref(s.Error), "disk of ") || len(f.originalDeletedEvents(t)) != 1 {
		t.Errorf("the source: %s, %q; events %d; want it waiting for its disk", s.State, deref(s.Error), len(f.originalDeletedEvents(t)))
	}
	if err := os.Chmod(f.folder, 0o775); err != nil {
		t.Fatal(err)
	}
	if rep := f.pass(t); rep.Originals != 1 || exists(f.original) {
		t.Errorf("the folder read again: %+v; the original there %v", rep, exists(f.original))
	}
}

// While the library's own disk is away it is not told whether an event is
// recorded: the source stays retiring, and its event is not lost.
func TestAnEventWhoseDiskIsAwayIsNotLost(t *testing.T) {
	f := newRetireFixture(t)
	f.r.limits.rest = 0
	f.recordedBefore(t, "maxAudioChannels")
	event := deref(f.source(t, rtSource).RetireEventID)
	back := setAside(t, f.itemDir)
	// the folder it is mounted on
	if err := os.Mkdir(f.itemDir, 0o775); err != nil {
		t.Fatal(err)
	}
	if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 {
		t.Errorf("the pass: %+v", rep)
	}
	if s := f.source(t, rtSource); s.State != SourceRetiring || deref(s.RetireEventID) != event || !exists(f.original) {
		t.Errorf("the source: %s, event %s; the original there %v", s.State, deref(s.RetireEventID), exists(f.original))
	}
	back()
	if rep := f.pass(t); rep.Originals != 1 || len(f.originalDeletedEvents(t)) != 1 {
		t.Errorf("the disk there again: %+v; events %d", rep, len(f.originalDeletedEvents(t)))
	}
}

// The folder of a title's events may be left empty, by the one event taken back:
// that is no disk that is away, and a claim with no event is called off.
func TestAnEmptyFolderOfEventsIsNoDiskThatIsAway(t *testing.T) {
	f := newRetireFixture(t)
	s := f.claimed(t).src
	events := filepath.Dir(EventDir(f.itemDir, *s.RetireEventAt, *s.RetireEventID, EventOriginalDeleted))
	if err := os.MkdirAll(events, 0o775); err != nil {
		t.Fatal(err)
	}
	if some, err := HoldsSome(events); some || err != nil {
		t.Fatalf("the folder of events holds some: %v, %v", some, err)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = true WHERE id = $1`, rtFilm)
	if rep := f.pass(t); rep.Originals != 0 || rep.Failed != 0 {
		t.Errorf("the pass: %+v", rep)
	}
	f.kept(t)
}

// Nothing is told of an original whose folder can't be read, or that is there
// again, by whoever asks whether it left its place.
func TestAnOriginalThatCannotBeLookedAtHasNotLeft(t *testing.T) {
	f := newRetireFixture(t)
	rt := f.claimed(t)
	want := func(says string) {
		t.Helper()
		later := new(unanswered)
		if err := f.r.left(t.Context(), f.p, rt); !errors.As(err, &later) || !strings.Contains(later.msg, says) {
			t.Errorf("it says %v; want %q", err, says)
		}
	}
	want("there again")
	if os.Geteuid() != 0 { // root reads every folder
		if err := os.Chmod(f.folder, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(f.folder, 0o775) })
		want("not ready")
	}
}

// A superseded original with no record has no event, and is noted as deleted only
// where it certainly left its place.
func TestASupersededOriginalWithoutARecordWhoseDiskIsAway(t *testing.T) {
	f := newRetireFixture(t)
	f.r.limits.rest = 0
	f.supersede(t, true, withFiveOne)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET recordedat = NULL, state = 'retiring', retireeventid = $2,
		retireeventat = date_trunc('second', now()) WHERE id = $1`, rtSource, NewID())
	if err := os.RemoveAll(f.sourceDir); err != nil {
		t.Fatal(err)
	}
	back := setAside(t, f.p.Arrivals)
	f.passKeeping(t)
	if s := f.source(t, rtSource); s.State != SourceRetiring || !strings.HasPrefix(deref(s.Error), "disk of ") {
		t.Errorf("the arrivals away: the source %s, %q", s.State, deref(s.Error))
	}
	back()
	if err := os.Remove(f.original); err != nil {
		t.Fatal(err)
	}
	f.pass(t)
	if s := f.source(t, rtSource); s.State != SourceDeleted {
		t.Errorf("the original gone: the source %s, %q", s.State, deref(s.Error))
	}
}

// An extra's original is noted as deleted the same way.
func TestAnExtrasOriginalWhoseDiskIsAwayIsNotNotedDeleted(t *testing.T) {
	f := newRetireFixture(t)
	const extra = "e3e3e3e3-0000-4000-8000-000000000003"
	anExtra(t, f, extra)
	f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
	f.execSQL(t, `UPDATE com_nalet_katalog_items SET retirehold = false`)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted'`)
	setAside(t, f.p.Extras)
	rep, err := f.r.Pass(t.Context())
	if rep.Extras != 0 || err == nil || !strings.Contains(err.Error(), "disk of "+f.p.Extras+": not ready") {
		t.Errorf("the pass: %+v, %v", rep, err)
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE id = $1 AND sourcedeletedat IS NULL`, extra); n != 1 {
		t.Error("the extra's original is noted as deleted")
	}
}
