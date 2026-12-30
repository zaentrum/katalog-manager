package moves

import (
	"context"
	"os"
	"path/filepath"
	"slices"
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
// finds it whole; while that check is made again by itself, no move reads it. An
// admin's order goes as ever.
func TestL_C33_TheFieldDoesNotMoveATitleThatFails(t *testing.T) {
	for _, of := range []string{"its version", "its original"} {
		t.Run(of, func(t *testing.T) {
			w := newWorld(t)
			w.set(library.SettingLayout, library.LayoutV2)
			if of == "its original" {
				w.set(library.SettingVerifyAgain, "30") // a version's is made with library.verify.new too
			}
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

// Where nothing makes the failed check of a title again by itself, each try of the
// field reads the title once: damaged still it stays, and put right it goes, its
// failure cleared.
func TestL_C33_TheFieldReadsATitleNothingElseReadsAgain(t *testing.T) {
	for _, of := range []string{"its version", "its original"} {
		t.Run(of, func(t *testing.T) {
			w := newWorld(t)
			w.set(library.SettingLayout, library.LayoutV2)
			w.set(library.SettingVerifyAgain, "0")
			rel := folder(film, "")
			path := filepath.Join(w.movie(film), "versions", versionOf(film), "original.mkv")
			if of == "its version" {
				w.set(library.SettingVerifyNew, library.VerifyNewOff)
				path = filepath.Join(filepath.Dir(path), "hls/v0/seg0.m4s")
			}
			w.finished(film, 9)
			good, err := os.ReadFile(path)
			must(t, err)
			bad := slices.Clone(good)
			bad[0] ^= 1
			w.write(path, string(bad))
			w.keep(rel)
			failed := func() bool {
				return w.count(`SELECT (SELECT count(*) FROM com_nalet_katalog_itemversions WHERE failedat IS NOT NULL)
					+ (SELECT count(*) FROM com_nalet_katalog_itemsources WHERE failedat IS NOT NULL)`) != 0
			}
			read := w.begins()
			for try := 1; try <= 3; try++ {
				w.field("media", "fast")
				w.later(2 * restLeast)
				w.pass()
				w.pass()
				if is := w.move(film); is != "stays damaged" || *read != try || w.lies(film) != w.two.Media || !failed() {
					t.Fatalf("try %d: %q, read %d times, on %s, failed %t", try, is, *read, w.lies(film), failed())
				}
			}
			w.write(path, string(good))
			w.keep(rel)
			w.field("media", "fast")
			w.later(2 * restLeast)
			w.pass()
			if *read != 4 || w.lies(film) != w.two.Fast || failed() {
				t.Fatalf("put right: %q, read %d times, on %s, failed %t", w.move(film), *read, w.lies(film), failed())
			}
			w.whole("put right")
		})
	}
}

// A check of the title that failed while a move read it is newer than what the
// move read, and is not cleared by it: the field leaves the title where it is, and
// an admin's move takes the failure along.
func TestL_C33_AFailureNewerThanTheMovesReadingStands(t *testing.T) {
	for _, by := range []string{"the field", "an admin"} {
		t.Run(by, func(t *testing.T) {
			w := newWorld(t)
			w.set(library.SettingLayout, library.LayoutV2)
			w.movie(film)
			w.finished(film, 9)
			came := false
			w.s.at = func(step string) {
				if step != "copied" || came {
					return
				}
				came = true
				s, err := library.SourceByID(context.Background(), w.st.Pool(), sourceOf(film))
				must(t, err)
				library.KeepOriginalFailure(context.Background(), w.st.Pool(), s, w.s.now(), "is another")
			}
			to := w.two.Media
			if by == "the field" {
				w.field("media", "fast")
			} else {
				w.order(film, "fast")
				to = w.two.Fast
			}
			w.pass()
			_, _, failed, sentence := w.keptOf(film)
			if !came || failed == nil || w.lies(film) != to {
				t.Fatalf("came %t; failed %v %q; on %s, %q", came, failed, sentence, w.lies(film), w.move(film))
			}
			if is := w.move(film); by == "the field" && is != "stays damaged" {
				t.Errorf("its move: %q", is)
			}
			w.whole(by)
		})
	}
}
