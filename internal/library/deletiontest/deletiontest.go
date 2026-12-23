// Package deletiontest has a deletion of a file run at each step of whoever
// writes a row of the catalog that names it, for the tests of the places that
// do.
package deletiontest

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Place is a place that gives a title a file.
type Place struct {
	Store *store.Store
	Cfg   config.Config
	// Path is where it is told the file is.
	Path string
	// Table is the table whose row names the file.
	Table string
	// Take has the place take the file in, and reports whether it says it did.
	Take func() bool
	// Named counts the rows that name the file at Path.
	Named func() int
}

// Races runs, for a place open makes anew each time, a deletion of its file at
// each step of it: it ends with the file and a row that names it, or with
// neither. open makes the place's file in dir, a folder that is reached by the
// name given too when that is another.
func Races(t *testing.T, open func(t *testing.T, linked bool) Place) {
	remove := os.Remove
	for name, c := range map[string]struct {
		linked bool // the deletion comes by another name of the file
		remove func(path string) error
		named  int
	}{
		"the file goes, by its name, once it was read":              {remove: remove},
		"the file goes, by another name, before the row is written": {linked: true, remove: remove},
		"another file takes its place": {linked: true, remove: func(path string) error {
			if err := os.WriteFile(path+".new", []byte("another"), 0o644); err != nil {
				return err
			}
			return os.Rename(path+".new", path)
		}},
		"the file stays after all": {linked: true, remove: func(string) error { return nil }, named: 1},
	} {
		t.Run(name, func(t *testing.T) {
			p := open(t, c.linked)
			before := read(t, p.Path)
			took := make(chan bool, 1)
			hold, err := look(t, p).Delete(context.Background(), p.Store.Pool(), going(t, p.Path, c.linked), func() error {
				go func() { took <- p.Take() }()
				if c.linked {
					storetest.Waiting(t, p.Store)
				} else {
					waitingForItsName(t, p.Store)
				}
				return c.remove(p.Path)
			})
			if err != nil || hold.Why != "" {
				t.Fatalf("the deletion: %+v, %v", hold, err)
			}
			if got := <-took; got != (c.named == 1) {
				t.Errorf("the place says it took the file: %v", got)
			}
			if got := p.Named(); got != c.named {
				t.Errorf("%d rows name the file, want %d", got, c.named)
			}
			if c.named == 1 && !bytes.Equal(before, read(t, p.Path)) {
				t.Error("the file is not the one it was")
			}
		})
	}
	t.Run("the row is written, and not committed", func(t *testing.T) {
		p := open(t, true)
		written, release := storetest.Paused(t, p.Store, p.Table)
		took := make(chan bool, 1)
		go func() { took <- p.Take() }()
		written()
		l, g := look(t, p), going(t, p.Path, true)
		type end struct {
			hold library.Hold
			err  error
		}
		deleted := make(chan end, 1)
		go func() {
			hold, err := l.Delete(context.Background(), p.Store.Pool(), g, func() error { return remove(p.Path) })
			deleted <- end{hold, err}
		}()
		storetest.Waiting(t, p.Store)
		release()
		if !<-took {
			t.Error("the place does not take the file")
		}
		if e := <-deleted; e.err != nil || e.hold.Why == "" {
			t.Errorf("the deletion: %+v, %v; want the file kept", e.hold, e.err)
		}
		if got := p.Named(); got != 1 {
			t.Errorf("%d rows name the file, want one", got)
		}
		read(t, p.Path)
	})
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func look(t *testing.T, p Place) *library.Look {
	t.Helper()
	l, err := library.LookOf(context.Background(), p.Store.Pool(), p.Cfg)
	if err != nil {
		t.Fatal(err)
	}
	l.Wait = 20 * time.Second
	return l
}

// going is the file at path as a deletion names it: by path, or by the name it
// has in the folder that its own is a link to.
func going(t *testing.T, path string, linked bool) library.Going {
	t.Helper()
	if linked {
		// The folder's own link alone: a link above it is part of the library's
		// name for its folder.
		dir, err := os.Readlink(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		path = filepath.Join(dir, filepath.Base(path))
	}
	g, err := library.GoingAt(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// waitingForItsName is until someone waits for the name of a file that a
// deletion has.
func waitingForItsName(t *testing.T, st *store.Store) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if storetest.Count(t, st, `SELECT count(*) FROM pg_locks l JOIN pg_stat_activity a USING (pid)
			WHERE l.locktype = 'advisory' AND NOT l.granted AND a.datname = current_database()
			  AND a.query LIKE '%com_nalet_katalog_playbackassets:%'`) > 0 {
			return
		}
	}
	t.Fatal("no one waited for the file's name")
}
