package library

import (
	"strings"
	"testing"
)

// volumeGone takes the library's volume away just before the retirement's event
// is written, leaving its empty mount point, and answers what brings it back.
func (f *retireFixture) volumeGone(t *testing.T) (back func()) {
	t.Helper()
	Guard(f.cfg)
	root, was := f.p.Root, recording
	t.Cleanup(func() { recording = was })
	recording = func() {
		recording = was
		moveTo(t, root, root+".away")
		makeDir(t, root)
	}
	return func() {
		t.Helper()
		if got := holding(t, root); len(got) != 0 {
			t.Errorf("made in the mount point: %v", got)
		}
		removeAll(t, root)
		moveTo(t, root+".away", root)
		f.r = NewRetirer(f.st.Pool(), f.cfg, f.r.steps) // none of its rests
	}
}

// A retirement whose event cannot be written because the volume went waits: no
// step fails, nothing is deleted or recorded, and it ends once the volume is
// back.
func TestARetirementWaitsForTheLibraryToRecordItsEvent(t *testing.T) {
	f := newRetireFixture(t)
	back := f.volumeGone(t)
	// a retirement that waits is told in the pass's answer
	if rep := f.passKeeping(t); rep.Originals != 0 {
		t.Fatalf("the pass the library left: %+v", rep)
	}
	if step := f.step(t, rtFilm); !strings.HasPrefix(step, "pending 0 error=- ") || !strings.Contains(step, "asked again later") {
		t.Errorf("the retire step: %s", step)
	}
	back()
	if s := f.source(t, rtSource); s.State == SourceDeleted || !exists(f.original) {
		t.Errorf("the source: %s", s.State)
	}
	if rep := f.pass(t); rep.Originals != 1 || rep.Failed != 0 {
		t.Errorf("the volume back: %+v, step %s", rep, f.step(t, rtFilm))
	}
}

// The same of an original another file took the place of, whose title's retire
// step is left alone.
func TestASupersededRetirementWaitsForTheLibraryToRecordItsEvent(t *testing.T) {
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	back := f.volumeGone(t)
	if rep := f.passKeeping(t); rep.Superseded != 0 {
		t.Fatalf("the pass the library left: %+v", rep)
	}
	if s := f.source(t, rtSource); !strings.Contains(deref(s.Error), "asked again later") {
		t.Errorf("the source: %s, %s", s.State, deref(s.Error))
	}
	back()
	rep := f.pass(t)
	if s := f.source(t, rtSource); s.State != SourceDeleted || deref(s.DeletedBy) != SupersededRetiredBy || rep.Failed != 0 {
		t.Errorf("the volume back: %+v, the source %s", rep, s.State)
	}
}
