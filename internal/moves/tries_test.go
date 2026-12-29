package moves

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// ---- what fails ----

// unreadable has the file at path not be read by anybody, until back is called.
func unreadable(t *testing.T, path string) (back func()) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	must(t, os.Chmod(path, 0))
	back = func() { _ = os.Chmod(path, 0o644) }
	t.Cleanup(back)
	return back
}

// logged is what is logged from now on until the test ends.
func logged(t *testing.T) *bytes.Buffer {
	t.Helper()
	was := log.Writer()
	t.Cleanup(func() { log.SetOutput(was) })
	var said bytes.Buffer
	log.SetOutput(&said)
	return &said
}

// file is the file the one move there is names, "" for none.
func (w *world) file() string {
	w.t.Helper()
	all, err := w.st.MovesIn(context.Background(), store.MoveWaiting, store.MoveStays)
	must(w.t, err)
	if len(all) != 1 {
		w.t.Fatalf("%d moves wait or stay", len(all))
	}
	return all[0].File
}

// begins counts how often the copy of a title is begun.
func (w *world) begins() *int {
	n := new(int)
	w.s.at = func(step string) {
		if step == "copying" {
			*n++
		}
	}
	return n
}

// A title with a file that can't be read is tried again after 1, 5, 15 and 60 minutes,
// and not before; the fifth failure is the last: it stays, with no copy and no room, until
// it is ordered again. The log has the cause once.
func TestL_C27_AFileThatCantBeRead(t *testing.T) {
	w := newWorld(t)
	path := library.VersionDir(w.movie(film), versionOf(film)) + "/original.mkv"
	back := unreadable(t, path)
	w.clock(12)
	w.s.tries = tries
	w.order(film, "fast")
	begun, said := w.begins(), logged(t)
	w.pass()
	for n, wait := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour} {
		w.moves(film, "waiting retry")
		if is := w.file(); is != "" {
			t.Errorf("it is tried again, and names %q", is)
		}
		w.later(wait - time.Second)
		w.pass()
		if *begun != n+1 {
			t.Fatalf("a second before %s are over it was begun %d times", wait, *begun)
		}
		w.later(time.Second)
		w.pass()
		if *begun != n+2 {
			t.Fatalf("after %s it was begun %d times", wait, *begun)
		}
	}
	w.moves(film, "stays failed")
	if is := w.file(); is != "versions/"+versionOf(film)+"/original.mkv" {
		t.Errorf("it says that %q failed", is)
	}
	w.clean("failed")
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storageplaces`); n != 0 {
		t.Error("room is promised to a title that stays")
	}
	if n := w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE copied = 0 AND readback = 0`); n != 1 {
		t.Error("some of it is copied still")
	}
	if n := strings.Count(said.String(), "is tried again: "); n != 1 {
		t.Errorf("the cause is logged %d times:\n%s", n, said)
	}
	if last := said.String()[strings.LastIndex(said.String(), "stays on"):]; !strings.Contains(last, path) {
		t.Errorf("the log says of the last failure: %s", last)
	}
	w.later(48 * time.Hour)
	w.pass()
	if *begun != 5 {
		t.Errorf("it was begun %d times", *begun)
	}
	w.order(film, "fast")
	w.moves(film, "waiting turn")
	w.pass()
	w.moves(film, "waiting retry")
	if n := strings.Count(said.String(), "is tried again: "); *begun != 6 || n != 2 {
		t.Errorf("ordered again it was begun %d times, and the cause is logged %d times", *begun, n)
	}
	back()
	w.whole("failed")
	w.goesOn()
	w.order(film, "fast") // and does not wait for its time
	w.settles()
	w.moves(film, store.MoveMoved)
	w.clock(12)
	w.ends("it can be read", w.two.Fast)
}

// What fails and is of no file of the title, as a storage on which no copy can be begun,
// names none.
func TestL_C27_AFailureThatIsOfNoFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes everywhere")
	}
	w := newWorld(t)
	w.movie(film)
	work := w.two.Fast + "/.work"
	must(t, os.Chmod(work, 0o555))
	defer func() { _ = os.Chmod(work, 0o755) }()
	w.order(film, "fast")
	for range len(tries) + 1 {
		w.pass()
	}
	w.moves(film, "stays failed")
	if is := w.file(); is != "" {
		t.Errorf("it names %q", is)
	}
	w.whole("failed")
	must(t, os.Chmod(work, 0o755))
	w.order(film, "fast")
	w.ends("a copy can be begun", w.two.Fast)
}

// The failures are counted one after another: a wait for anything else, an order and a
// restart begin anew. Hours in which no title moves do not, nor another title's move.
func TestL_C27_TheFailuresBeginAnew(t *testing.T) {
	for _, c := range []struct {
		name string
		do   func(w *world)
		anew bool
	}{
		{"a wait for work", func(w *world) {
			w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE item_id = $1`, film)
			w.pass()
			w.moves(film, "waiting work")
			w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE item_id = $1`, film)
		}, true},
		{"a storage that was away", func(w *world) {
			back := storagetest.Ways[0].Take(w.t, w.two, w.two.Fast)
			w.pass()
			w.moves(film, "waiting storage-away")
			back()
		}, true},
		{"an order", func(w *world) { w.order(film, "fast"); w.moves(film, "waiting turn") }, true},
		{"a restart", func(w *world) { w.s = w.instance() }, true},
		{"the hours", func(w *world) {
			w.set("library.move.window", "14:00-15:00")
			w.pass()
			w.moves(film, "waiting retry")
			w.set("library.move.window", "")
		}, false},
		{"another title that moves", func(w *world) {
			w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'done' WHERE item_id = $1`, other)
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWorld(t)
			unreadable(t, library.VersionDir(w.movie(film), versionOf(film))+"/original.mkv")
			w.movie(other) // it is ordered first, and waits
			w.exec(`UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE item_id = $1`, other)
			w.clock(12)
			w.order(other, "fast")
			w.order(film, "fast")
			for range 4 {
				w.pass()
				w.moves(film, "waiting retry")
			}
			c.do(w)
			w.pass()
			if !c.anew {
				w.moves(film, "stays failed")
				if c.name == "another title that moves" {
					w.moves(other, store.MoveMoved)
				}
				return
			}
			for range 3 {
				w.moves(film, "waiting retry")
				w.pass()
			}
			w.moves(film, "waiting retry")
			w.pass()
			w.moves(film, "stays failed")
		})
	}
}

// A file of the record that can't be read says nothing of what the record holds: the
// title is tried again, and is not damaged.
func TestL_C27_ARecordThatCantBeRead(t *testing.T) {
	for _, name := range []string{library.CompleteFile, library.PackageFile, library.SumsFile, library.VersionFile} {
		w := newWorld(t)
		back := unreadable(t, library.VersionDir(w.movie(film), versionOf(film))+"/"+name)
		w.order(film, "fast")
		w.pass()
		if is := w.move(film); is != "waiting retry" {
			t.Errorf("%s can't be read: %q", name, is)
		}
		back()
		w.ends(name+" can be read", w.two.Fast)
	}
}

// A catalog that does not answer counts as no failure, however often: only what is of a
// file, or what the catalog refuses, does.
func TestL_C27_ACatalogThatDoesNotAnswer(t *testing.T) {
	ctx := context.Background()
	_, refused := pgconn.Connect(ctx, "postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=5")
	file := func(err error) error { return &fs.PathError{Op: "read", Path: "/x", Err: err} }
	no := func(code string) error { return fmt.Errorf("asked: %w", &pgconn.PgError{Code: code}) }
	for _, c := range []struct {
		name string
		err  error
		is   bool
	}{
		{"no connection", refused, true},
		{"a connection that broke", fmt.Errorf("asked: %w", io.ErrUnexpectedEOF), true},
		{"no answer in time", context.DeadlineExceeded, true},
		{"it is shut down", no("57P01"), true},
		{"it has too many connections", no("53300"), true},
		{"it gave the write up", no("40P01"), true},
		{"others hold the rows", no("55P03"), true},
		{"a switch nobody knows the end of", &unsure{io.EOF, io.EOF}, true},
		{"it refuses the write", no("23514"), false},
		{"a trigger refuses it", no("P0001"), false},
		{"a file that can't be read", file(syscall.EIO), false},
		{"a file whose server went", file(syscall.ECONNRESET), false},
		{"a link that can't be made", &os.LinkError{Op: "rename", Err: syscall.EACCES}, false},
		{"something else", errors.New("something else"), false},
	} {
		if is := unanswered(c.err); c.err == nil || is != c.is {
			t.Errorf("%s: %t: %v", c.name, is, c.err)
		}
	}
	w := newWorld(t)
	w.clock(12)
	w.s.tries = tries
	m := store.StorageMove{ID: "m", State: store.MoveWaiting, Reason: store.MoveForRetry}
	ends := func(err error, want string, rests time.Duration) {
		t.Helper()
		err = w.s.judged(m, err)
		var waits *held
		var stay *stays
		is := fmt.Sprint(err)
		if errors.As(err, &waits) {
			is = waits.reason
		} else if errors.As(err, &stay) {
			is = stay.reason
		}
		if is != want || w.s.failed["m"].until.Sub(w.s.now()) != rests && want == "retry" {
			t.Errorf("%q until %s, not %q for %s", is, w.s.failed["m"].until, want, rests)
		}
	}
	for range 10 {
		ends(refused, "retry", time.Minute)
	}
	ends(file(syscall.EIO), "retry", time.Minute)
	ends(refused, "retry", time.Minute)
	ends(file(syscall.EIO), "retry", 5*time.Minute)
	ends(file(syscall.EIO), "retry", 15*time.Minute)
	ends(refused, "retry", 15*time.Minute)
	ends(file(syscall.EIO), "retry", time.Hour)
	ends(file(syscall.EIO), "failed", 0)
	ends(file(syscall.EIO), "retry", time.Minute)
	ends(file(syscall.EIO), "retry", 5*time.Minute)
	ends(&held{reason: store.MoveForWork}, "work", 0) // and it begins anew
	ends(file(syscall.EIO), "retry", time.Minute)
}

// ---- a move that waits for room ----

// A move that waits for room is asked with what is known of its size, before anything:
// it stays as it is, nothing of its title is listed, and nothing is logged. That holds
// where the size on record would fit too and what its folder holds does not.
func TestL_C27_AMoveThatWaitsForRoom(t *testing.T) {
	for _, onRecord := range []bool{false, true} {
		t.Run(fmt.Sprintf("the size on record fits %t", onRecord), func(t *testing.T) {
			w := newWorld(t)
			dir := w.movie(film)
			room := int64(100)
			if onRecord {
				p, err := w.s.Plan(context.Background(), film, "fast")
				must(t, err)
				room = p.Bytes + 1
			}
			w.two.Room(w.two.Fast, 1000*storagetest.GB, 50*storagetest.GB+room)
			w.two.Ask(t)
			w.order(film, "fast")
			w.pass()
			w.moves(film, "waiting no-room")
			row := func() (is string) {
				t.Helper()
				must(t, w.st.Pool().QueryRow(context.Background(), `SELECT since || ' ' || bytes || ' ' || copied || ' ' || state || ' ' || reason
					FROM com_nalet_katalog_storagemoves`).Scan(&is))
				return is
			}
			first := row()
			var mu sync.Mutex
			var asked, steps []string
			over := w.two.Hold(func(op, path string) bool {
				if path == dir || strings.HasPrefix(path, dir+"/") {
					mu.Lock()
					defer mu.Unlock()
					asked = append(asked, op+" "+strings.TrimPrefix(path, dir))
				}
				return false
			})
			w.s.at = func(step string) { steps = append(steps, step) }
			said := logged(t)
			for range 3 {
				w.pass()
				if is := row(); is != first {
					t.Errorf("the row was %q, and is %q", first, is)
				}
			}
			mu.Lock()
			if len(asked) > 0 || len(steps) > 0 || said.Len() > 0 {
				t.Errorf("its folder was asked %v, the steps were %v, and the log says %s", asked, steps, said)
			}
			mu.Unlock()
			over()
			w.goesOn()
			w.two.Room(w.two.Fast, 1000*storagetest.GB, 500*storagetest.GB)
			w.two.Ask(t)
			w.ends("room", w.two.Fast)
		})
	}
}

// A title that became smaller while it waits for room is not held to the size it had.
func TestL_C27_ATitleThatBecameSmallerWhileItWaits(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 50*storagetest.GB+100)
	w.two.Ask(t)
	w.order(film, "fast")
	w.pass()
	w.pass()
	w.moves(film, "waiting no-room")
	var bytes int64 // what its folder holds, as it was listed
	must(t, w.st.Pool().QueryRow(context.Background(), `SELECT bytes FROM com_nalet_katalog_storagemoves`).Scan(&bytes))
	w.two.Room(w.two.Fast, 1000*storagetest.GB, 50*storagetest.GB+bytes-1)
	w.two.Ask(t)
	w.pass()
	w.moves(film, "waiting no-room")
	must(t, os.Remove(dir+"/metadata/poster.jpg"))
	w.exec(`UPDATE com_nalet_katalog_itemversions SET verifiedat = now()`) // and the catalog has something of it changed
	w.keep(folder(film, ""))
	w.pass()
	w.moves(film, store.MoveMoved)
	w.whole("smaller")
}

// ---- an old folder that stays ----

// An old folder that has to stay is looked at again after an hour, not with each pass,
// and at once by a service that was just started; one whose storage was away is looked at
// as soon as that is back.
func TestL_C27_AnOldFolderThatStays(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	w.order(film, "fast")
	w.pass()
	w.clock(12)
	at := w.two.OnFast(library.VersionDir(dir, versionOf(film)) + "/original.mkv")
	must(t, os.Rename(at, at+".away"))
	w.later(Kept)
	looks := 0
	started := func() {
		w.s = w.instance()
		w.s.rest = time.Hour
		w.s.at = func(step string) {
			if step == "leaving" {
				looks++
			}
		}
	}
	started()
	is := func(when string, want int) {
		t.Helper()
		if w.pass(); looks != want {
			t.Errorf("%s: it was looked at %d times, not %d", when, looks, want)
		}
		if len(w.files(dir)) != len(w.has[folder(film, "")]) {
			t.Fatalf("%s: the folder went", when)
		}
	}
	is("a day later", 1)
	is("at once", 1)
	w.later(59 * time.Minute)
	is("within the hour", 1)
	w.later(time.Minute)
	is("an hour later", 2)
	is("at once", 2)
	started()
	is("started again", 3)
	w.later(time.Hour)
	back := storagetest.Ways[0].Take(t, w.two, w.two.Fast)
	is("its new storage is away", 3)
	back()
	must(t, os.Rename(at+".away", at))
	w.settles()
	w.gone("the storage and the file are back", w.two.Media, folder(film, ""))
	w.whole("the old folder went")
}
