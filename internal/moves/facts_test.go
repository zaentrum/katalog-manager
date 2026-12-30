package moves

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/library"
)

// spoil has the file rel of the version of the film be another than its record
// says, as many bytes.
func (w *world) spoil(rel string) {
	w.t.Helper()
	path := filepath.Join(library.VersionDir(filepath.Join(w.lies(film), folder(film, "")), versionOf(film)), rel)
	b, err := os.ReadFile(path)
	must(w.t, err)
	b[0] ^= 1
	fi, err := os.Stat(path)
	must(w.t, err)
	must(w.t, os.WriteFile(path, b, 0o644))
	must(w.t, os.Chtimes(path, fi.ModTime(), fi.ModTime()))
	w.keep(folder(film, ""))
}

// told are the facts that wait, in one line each.
func (w *world) told() (out []string) {
	w.t.Helper()
	for _, f := range factstest.Send(w.t, w.st) {
		out = append(out, f.Settled())
	}
	return out
}

// A move reads every file of a title: its version is told whole with the move,
// not where the move's end rolls back, and broken where a file of its package
// is another than its record says. An original that is another says nothing of
// the version.
func TestAMoveTellsWhatItFindsOfTheVersion(t *testing.T) {
	of := " item=" + film + " version=" + versionOf(film)
	for _, c := range []struct {
		name, spoiled, is string
		want              []string
	}{
		{"whole", "", "moved", []string{"version.verified whole" + of}},
		{"a file of its package is another", "hls/v0/seg0.m4s", "stays damaged", []string{"version.verified broken" + of}},
		{"its original is another", "original.mkv", "stays damaged", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			factstest.On(t, w.st)
			if c.spoiled != "" {
				w.spoil(c.spoiled)
			}
			w.order(film, "fast")
			for range 3 {
				w.pass()
				w.later(restMost)
			}
			if is := w.move(film); is != c.is {
				t.Fatalf("it is %q, want %q", is, c.is)
			}
			if got := w.told(); !slices.Equal(got, c.want) {
				t.Errorf("told %q, want %q", got, c.want)
			}
		})
	}

	// the move begun again finds files it copied before, which it does not read
	// anew: it notes no full check of the version, and tells none
	t.Run("rolled back", func(t *testing.T) {
		w := newWorld(t)
		w.movie(film)
		factstest.On(t, w.st)
		w.order(film, "fast")
		undo := factstest.RollBack(t, w.st)
		_ = w.s.Pass(t.Context())
		undo()
		if got := w.told(); len(got) > 0 {
			t.Errorf("it told %q", got)
		}
		for range 3 {
			w.later(restMost)
			w.pass()
		}
		if is, got := w.move(film), w.told(); is != "moved" || len(got) > 0 {
			t.Errorf("begun again it is %q and told %q", is, got)
		}
	})
}
