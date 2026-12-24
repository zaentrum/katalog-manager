package library

import (
	"bytes"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
)

// loggedText is what the service logged, which passes write and a test reads.
type loggedText struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *loggedText) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// lines are the lines logged since they were asked last that hold part.
func (l *loggedText) lines(part string) (out []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, line := range strings.Split(l.b.String(), "\n") {
		if strings.Contains(line, part) {
			out = append(out, line)
		}
	}
	l.b.Reset()
	return out
}

// logged has the log of the test t kept, beside where it goes.
func logged(t *testing.T) *loggedText {
	t.Helper()
	l := &loggedText{}
	log.SetOutput(io.MultiWriter(os.Stderr, l))
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return l
}

// The reasons of the contract's check go to the log in its own words, once for
// a title and not again until its answer changes, on every path that asks it:
// what the console says of it is in words of its own.
func TestTheChecksReasonsGoToTheLogOnce(t *testing.T) {
	const programs, chapters = "programs (", "chapters ("
	// more than twoProgrammes: a chapter the package's version hasn't
	andAChapter := func(w *wholeTitle) {
		twoProgrammes(t)(w)
		w.Probe["chapters"] = []any{map[string]any{"id": 0, "start_time": "0.000000", "end_time": "10.000000"}}
	}
	one := func(t *testing.T, what string, got []string, parts ...string) {
		t.Helper()
		if len(got) != 1 {
			t.Errorf("%s: %d lines of its reasons %q; want one", what, len(got), got)
			return
		}
		for _, part := range append(parts, rtSource, rtFilm) {
			if !strings.Contains(got[0], part) {
				t.Errorf("%s: %q; want it to say %q", what, got[0], part)
			}
		}
	}
	t.Run("an original the job looks at again and again", func(t *testing.T) {
		f, _ := newWholeFixture(t, twoProgrammes(t))
		l := logged(t)
		for i := range 3 {
			f.held(t, olderChecks[0]) // due again
			f.passKeeping(t)
			if got := l.lines(programs); i == 0 {
				one(t, "the first pass", got, rtVersion)
			} else if len(got) > 0 {
				t.Errorf("pass %d says the same again: %q", i+1, got)
			}
		}
		f.whole(t, andAChapter)
		f.held(t, olderChecks[0])
		f.passKeeping(t)
		one(t, "another answer", l.lines(programs), chapters)
	})
	t.Run("an original whose event is recorded", func(t *testing.T) {
		f, _ := newWholeFixture(t, twoProgrammes(t))
		f.recordedBefore(t)
		l := logged(t)
		f.passKeeping(t)
		one(t, "the pass", l.lines(programs), rtVersion)
	})
	t.Run("a superseded original", func(t *testing.T) {
		f, _ := newWholeFixture(t, twoProgrammes(t))
		f.wholeMaster(t)
		l := logged(t)
		for i := range 3 {
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET supersededhold = NULL, error = NULL WHERE id = $1`, rtSource)
			f.passKeeping(t)
			if got := l.lines(programs); i == 0 {
				one(t, "the first pass", got, rtNewVersion)
			} else if len(got) > 0 {
				t.Errorf("pass %d says the same again: %q", i+1, got)
			}
		}
	})
	t.Run("a dry run of a list", func(t *testing.T) {
		f, _ := newWholeFixture(t, twoProgrammes(t))
		lf := listFixtureOf(t, f)
		l := logged(t)
		lf.dry(t, rtFilm)
		one(t, "the dry run", l.lines(programs), rtVersion)
	})
	t.Run("one that goes whole", func(t *testing.T) {
		f, _ := newWholeFixture(t, nil)
		l := logged(t)
		f.deletedBy(t, "a whole title")
		if got := l.lines("the deletion check"); len(got) > 0 {
			t.Errorf("reasons of an answer that has none: %q", got)
		}
	})
}
