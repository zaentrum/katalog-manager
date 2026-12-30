package moves

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// kept is what the catalog keeps of the checks of the original of the title id.
func (w *world) keptOf(id string) (sum string, whole, failed *time.Time, sentence string) {
	w.t.Helper()
	var s, f *string
	must(w.t, w.st.Pool().QueryRow(context.Background(), `SELECT keptsha256, wholeat, failedat, failure
		FROM com_nalet_katalog_itemsources WHERE id = $1`, sourceOf(id)).Scan(&s, &whole, &failed, &f))
	if s != nil {
		sum = *s
	}
	if f != nil {
		sentence = *f
	}
	return sum, whole, failed, sentence
}

// failing keeps a failed check of the version of the title id.
func (w *world) failing(id string) {
	w.t.Helper()
	var dir string
	must(w.t, w.st.Pool().QueryRow(context.Background(), `SELECT dir FROM com_nalet_katalog_itemversions WHERE id = $1`,
		versionOf(id)).Scan(&dir))
	if _, kept := library.KeepFailure(context.Background(), w.st.Pool(), versionOf(id), dir, "", time.Now(),
		&library.Failure{Sentence: "its chain does not hold: a segment is another", File: "hls/v0/seg0.m4s"}); !kept {
		w.t.Fatal("the failure was not kept")
	}
}

func (w *world) verifiedWhole(id string) {
	w.t.Helper()
	time.Sleep(2 * time.Millisecond)
	w.exec(`UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'full' WHERE id = $1`, versionOf(id), time.Now())
}

// forgets takes the failed check of the title id's original away without telling
// anyone, for a test of what else has the field try a title that stayed again: a
// move keeps a failure of what it finds damaged, and the field reads no title
// while one stands.
func (w *world) forgets(id string) {
	w.t.Helper()
	w.exec(`ALTER TABLE com_nalet_katalog_itemsources DISABLE TRIGGER check_found_whole`)
	w.exec(`UPDATE com_nalet_katalog_itemsources SET failedat = NULL, failure = NULL, retryat = NULL WHERE id = $1`, sourceOf(id))
	w.exec(`ALTER TABLE com_nalet_katalog_itemsources ENABLE TRIGGER check_found_whole`)
}

// A move that carried an original by its hash notes it as a check of it, and
// keeps the hash.
func TestL_C33_AMoveKeepsTheHashOfTheOriginalItCarried(t *testing.T) {
	w := newWorld(t)
	w.movie(film)
	began := time.Now()
	w.order(film, "fast")
	w.pass()
	sum, whole, failed, _ := w.keptOf(film)
	if sum != sha("the film "+film+strings.Repeat(".", 200)) || whole == nil || whole.Before(began.Add(-time.Second)) || failed != nil {
		t.Errorf("sum %q whole %v failed %v", sum, whole, failed)
	}
}

// An original a move finds not to be the one on record keeps that failure.
func TestL_C33_AMoveKeepsTheFailureOfTheOriginalItFinds(t *testing.T) {
	w := newWorld(t)
	dir := w.movie(film)
	original := library.VersionDir(dir, versionOf(film)) + "/original.mkv"
	w.write(original, "the film "+film+strings.Repeat(",", 200))
	w.order(film, "fast")
	w.pass()
	_, _, failed, sentence := w.keptOf(film)
	if failed == nil || !strings.Contains(sentence, original) {
		t.Errorf("failed %v %q, the move %q", failed, sentence, w.move(film))
	}
}

// A title whose version or original failed its check is not moved by itself: it
// is counted and listed as staying, as damaged, with the file, until a check
// finds it whole. An admin's order goes as ever.
func TestL_C33_TheFieldDoesNotMoveATitleThatFails(t *testing.T) {
	for _, of := range []string{"its version", "its original"} {
		t.Run(of, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.movie(other)
			w.finished(film, 9)
			if of == "its version" {
				w.failing(film)
			} else {
				w.exec(`UPDATE com_nalet_katalog_itemsources SET failedat = now(), failure = 'the original is another', retryat = now()
					WHERE id = $1`, sourceOf(film))
			}
			w.field("media", "fast")
			w.pass()
			if w.lies(film) != w.two.Media || w.lies(other) != w.two.Fast {
				t.Fatalf("film on %s, other on %s", w.lies(film), w.lies(other))
			}
			if is := w.move(film); is != "stays damaged" {
				t.Errorf("its move: %q", is)
			}
			if n := w.passing("media"); n != (store.Passing{Stay: 1}) {
				t.Errorf("after: %+v", n)
			}
			// the field set anew orders it again, and it is not read
			begun := w.begins()
			w.field("media", "fast")
			w.later(2 * restLeast)
			w.pass()
			if is := w.move(film); is != "stays damaged" || *begun != 0 || w.lies(film) != w.two.Media {
				t.Errorf("with the field set anew: %q, begun %d times, on %s", is, *begun, w.lies(film))
			}
			if of == "its version" {
				w.verifiedWhole(film)
			} else {
				w.exec(`UPDATE com_nalet_katalog_itemsources SET failedat = NULL, failure = NULL, retryat = NULL WHERE id = $1`,
					sourceOf(film))
			}
			w.later(restMost + time.Minute)
			w.ends("found whole", w.two.Fast)
		})
	}
	t.Run("an admin's order", func(t *testing.T) {
		w := newWorld(t)
		w.movie(film)
		w.failing(film)
		w.order(film, "fast")
		w.pass()
		if w.lies(film) != w.two.Fast {
			t.Fatalf("it lies on %s: %q", w.lies(film), w.move(film))
		}
	})
}
