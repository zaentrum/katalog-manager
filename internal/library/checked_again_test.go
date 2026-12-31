package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
)

// pacedReads counts what the paced readings read.
type pacedReads struct {
	mu    sync.Mutex
	bytes map[string]int64 // by file, the sum of what was read
	last  map[string]int64
	order []string
	at    []time.Time
}

// counted has atReread count, and do then after each part with how many parts
// there were.
func countedReads(t *testing.T, chunk int, then func(path string, n int)) *pacedReads {
	t.Helper()
	r := &pacedReads{bytes: map[string]int64{}, last: map[string]int64{}}
	was := rereadMost
	rereadMost = chunk
	atReread = func(path string, off int64) {
		r.mu.Lock()
		if off <= r.last[path] { // begun anew
			r.bytes[path] += off
		} else {
			r.bytes[path] += off - r.last[path]
		}
		r.last[path] = off
		if len(r.order) == 0 || r.order[len(r.order)-1] != path {
			r.order = append(r.order, path)
		}
		r.at = append(r.at, time.Now())
		n := len(r.at)
		r.mu.Unlock()
		if then != nil {
			then(path, n)
		}
	}
	t.Cleanup(func() { rereadMost, atReread = was, nil })
	return r
}

func (r *pacedReads) of(path string) int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bytes[path]
}

func (r *pacedReads) parts() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.at)
}

// rereader is a verifier that looks often, its clock what now holds.
func rereader(f *retireFixture, now *time.Time) *Verifier {
	v := verifierOf(f, now)
	v.look = time.Millisecond
	return v
}

// keptOriginal is what the catalog keeps of the checks of an original.
type keptOriginal struct {
	sum, sentence, how   string
	failed, retry, whole *time.Time
	tries                int
}

func originalOf(t *testing.T, f *retireFixture, id string) keptOriginal {
	t.Helper()
	s := f.source(t, id)
	k := keptOriginal{sum: deref(s.KeptSHA256), sentence: deref(s.Failure), how: deref(s.FailedHow), failed: s.FailedAt,
		retry: s.RetryAt, whole: s.WholeAt}
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT checktries FROM com_nalet_katalog_itemsources WHERE id = $1`, id).
		Scan(&k.tries); err != nil {
		t.Fatal(err)
	}
	return k
}

func sumOf(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func sizeOf(t *testing.T, path string) int64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Size()
}

// The setting is whole days from 0 to 3650; anything else is refused where it
// is set.
func TestL_C33_TheSettingIsWholeDays(t *testing.T) {
	for value, ok := range map[string]bool{"": true, "0": true, "1": true, "30": true, " 30 ": true, "3650": true,
		"-1": false, "3651": false, "1.5": false, "30d": false, "24h": false, "often": false} {
		if err := CheckSetting(SettingVerifyAgain, value); (err == nil) != ok {
			t.Errorf("%q: %v", value, err)
		}
	}
	s := Defaults()
	if s.VerifyAgain != 0 {
		t.Errorf("the default is %d", s.VerifyAgain)
	}
	s.set(SettingVerifyAgain, "90")
	if s.VerifyAgain != 90 || len(s.Problems) != 0 {
		t.Errorf("%d, %v", s.VerifyAgain, s.Problems)
	}
	s.set(SettingVerifyAgain, "soon")
	if len(s.Problems) != 1 {
		t.Errorf("an unreadable value is not said: %v", s.Problems)
	}
}

// A version and a kept original are read again once the check that last found
// them whole is older than the setting, and not before. The first reading of an
// original without a hash on record keeps one.
func TestL_C33_TheFilesAreReadAgainOnceTheirCheckIsOld(t *testing.T) {
	f := newRetireFixture(t)
	factstest.On(t, f.st)
	now := time.Now()
	v := rereader(f, &now)
	read := countedReads(t, 1<<20, nil)
	if rep := verifyPass(t, v); rep.Verified != 1 || rep.Originals != 0 || read.parts() != 0 {
		t.Fatalf("with 0: %+v, %d parts read again", rep, read.parts())
	}
	tells(t, f.st, "the first check", "version.verified whole item=film version=v1")
	f.set(t, SettingVerifyAgain, "30")
	now = now.AddDate(0, 0, 29)
	if rep := verifyPass(t, v); rep.Verified != 0 || rep.Originals != 0 || read.parts() != 0 {
		t.Fatalf("before the days are over: %+v", rep)
	}
	now = now.AddDate(0, 0, 2)
	if rep := verifyPass(t, v); rep.Verified != 1 || rep.Originals != 1 || rep.Left != 0 {
		t.Fatalf("after them: %+v", rep)
	}
	if k := checkOf(t, f, rtVersion); k.whole == nil || !k.whole.Equal(now.Truncate(time.Microsecond)) || k.level != VerifyFull {
		t.Errorf("the version: %+v", k)
	}
	o := originalOf(t, f, rtSource)
	if o.whole == nil || o.sum != sumOf(t, f.original) || o.failed != nil {
		t.Errorf("the original: %+v", o)
	}
	if read.of(f.original) != sizeOf(t, f.original) {
		t.Errorf("%d bytes of the original read", read.of(f.original))
	}
	tells(t, f.st, "the second check", "version.verified whole item=film version=v1")
	n := read.parts()
	if rep := verifyPass(t, v); rep.Verified+rep.Originals != 0 || read.parts() != n {
		t.Errorf("read again at once: %+v", rep)
	}
}

// What is wrong with a version or an original is found by the next reading,
// told once, keeps the title, and is gone once the file is put back.
func TestL_C33_ADamageIsFoundByTheNextReading(t *testing.T) {
	for _, of := range []string{"a version", "an original"} {
		for _, what := range []string{"a byte changed", "a file gone", "a file cut", "a file too many"} {
			if of == "an original" && what == "a file too many" {
				continue
			}
			t.Run(of+", "+what, func(t *testing.T) {
				f := newRetireFixture(t)
				factstest.On(t, f.st)
				f.set(t, SettingVerifyAgain, "30")
				path := filepath.Join(f.versionDir, aSegment)
				if of == "an original" {
					path = f.original
				}
				content, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now()
				v := rereader(f, &now)
				verifyPass(t, v)
				now = now.AddDate(0, 0, 31)
				verifyPass(t, v)
				saidOf(t, f.st)
				extra := filepath.Join(f.versionDir, "hls/v0/seg9.m4s")
				switch what {
				case "a byte changed":
					changed := slices.Clone(content)
					changed[len(changed)/2] ^= 1
					librarytest.Write(t, path, changed)
				case "a file gone":
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				case "a file cut":
					librarytest.Write(t, path, content[:len(content)-3])
				case "a file too many":
					librarytest.Write(t, extra, []byte("one more"))
				}
				now = now.AddDate(0, 0, 31)
				if rep := verifyPass(t, v); rep.Left != 1 || rep.Verified+rep.Originals != 1 {
					t.Fatalf("the reading: %+v", rep)
				}
				failed, sentence := false, ""
				if of == "a version" {
					k := checkOf(t, f, rtVersion)
					failed, sentence = k.failed != nil, k.sentence
					tells(t, f.st, "found broken", "version.verified broken item=film version=v1")
				} else {
					k := originalOf(t, f, rtSource)
					failed, sentence = k.failed != nil, k.sentence
					// no fact of an original: the one of its version, read with it
					tells(t, f.st, "found broken", "version.verified whole item=film version=v1")
				}
				if !failed || !strings.Contains(sentence, f.p.Root) {
					t.Fatalf("kept %t %q", failed, sentence)
				}
				why, err := KeptForCheck(context.Background(), f.st.Pool(), rtFilm)
				if err != nil || why == "" {
					t.Errorf("the title is not held: %q %v", why, err)
				}
				if what == "a file too many" {
					if err := os.Remove(extra); err != nil {
						t.Fatal(err)
					}
				} else {
					librarytest.Write(t, path, content)
				}
				now = now.Add(VerifyNewBackoff + time.Minute)
				if rep := verifyPass(t, v); rep.Left != 0 {
					t.Fatalf("once put back: %+v", rep)
				}
				if why, err := KeptForCheck(context.Background(), f.st.Pool(), rtFilm); err != nil || why != "" {
					t.Errorf("the title is held still: %q %v", why, err)
				}
			})
		}
	}
}

// The hash of an original is the one its record has, where it has one.
func TestL_C33_AnOriginalIsHeldAgainstItsRecord(t *testing.T) {
	f := newRetireFixture(t)
	f.set(t, SettingVerifyAgain, "1")
	wrong := strings.Repeat("ab", 32)
	f.rewriteRecord(t, func(rec map[string]any) {
		rec["file"].(map[string]any)["fixity"].(map[string]any)["sha256"] = "sha256:" + wrong
	}, nil)
	now := time.Now().AddDate(0, 0, 2)
	if rep := verifyPass(t, rereader(f, &now)); rep.Left != 1 {
		t.Fatalf("%+v", rep)
	}
	want := "the original " + f.original + " has the hash " + sumOf(t, f.original) + ", and its record says " + wrong
	if k := originalOf(t, f, rtSource); k.sentence != want || k.how != HowHash || k.sum != "" || k.whole != nil {
		t.Errorf("%+v, want %q", k, want)
	}
}

// With 0 nothing is read again, however old: the originals are never read.
func TestL_C33_WithZeroNothingIsReadAgain(t *testing.T) {
	f := newRetireFixture(t)
	now := time.Now()
	v := rereader(f, &now)
	read := countedReads(t, 1<<20, nil)
	verifyPass(t, v)
	now = now.AddDate(20, 0, 0)
	for _, value := range []string{"0", "", "-4", "often"} {
		f.set(t, SettingVerifyAgain, value)
		if rep := verifyPass(t, v); rep != (VerifyReport{}) || read.parts() != 0 {
			t.Errorf("%q: %+v", value, rep)
		}
	}
	if k := originalOf(t, f, rtSource); k.whole != nil || k.tries != 0 {
		t.Errorf("%+v", k)
	}
}

// A version never verified goes first, then whatever was checked longest ago.
func TestL_C33_TheLongestUncheckedIsReadFirst(t *testing.T) {
	f := newRetireFixture(t)
	const item, source, version = "7c9d0e1f-2a3b-4c5d-9e0f-1a2b3c4d5e6f", "8d0e1f2a-3b4c-4d5e-8f0a-2b3c4d5e6f7a",
		"9e1f2a3b-4c5d-4e6f-9a1b-3c4d5e6f7a8b"
	f.addMovie(t, item, source, version, "af2a3b4c-5d6e-4f7a-8b2c-4d5e6f7a8b9c", "Second Film")
	second := f.p.MovieDir(item)
	now := time.Now()
	age := func(table, id string, days int) {
		f.execSQL(t, `UPDATE `+table+` SET wholeat = $2 WHERE id = $1`, id, now.AddDate(0, 0, -days))
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET verifiedat = now() WHERE id = $1`, rtVersion)
	age("com_nalet_katalog_itemversions", rtVersion, 40)
	age("com_nalet_katalog_itemsources", rtSource, 60)
	age("com_nalet_katalog_itemsources", source, 50)
	f.set(t, SettingVerifyAgain, "30")
	v := rereader(f, &now)
	var order []string
	name := func(path string) string {
		switch {
		case path == f.original:
			return "the first original"
		case strings.HasSuffix(path, "Second Film.mkv"):
			return "the second original"
		case Within(f.versionDir, path):
			return "the first version"
		case Within(second, path):
			return "the second version"
		}
		return path
	}
	note := func(s string) {
		if len(order) == 0 || order[len(order)-1] != s {
			order = append(order, s)
		}
	}
	v.read = func(ctx context.Context, dir string, full bool) (*Chain, error) {
		note("new: " + name(dir))
		return VerifyVersionContext(ctx, dir, full)
	}
	countedReads(t, 1<<20, func(path string, _ int) { note(name(path)) })
	if rep := verifyPass(t, v); rep.Verified != 2 || rep.Originals != 2 {
		t.Fatalf("%+v", rep)
	}
	want := []string{"new: the second version", "the first original", "the second original", "the first version"}
	if !slices.Equal(order, want) {
		t.Errorf("read in the order %q, want %q", order, want)
	}
}

// big makes the fixture's original one of n bytes, as recorded.
func (f *retireFixture) big(t *testing.T, n int) {
	t.Helper()
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i / 4096)
	}
	librarytest.Write(t, f.original, b)
	size, qh1, err := QH1(f.original)
	if err != nil {
		t.Fatal(err)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET sizebytes = $2, qh1 = $3 WHERE id = $1`, rtSource, size, qh1)
}

// The reading goes no quicker than library.move.rate.
func TestL_C33_TheReadingKeepsTheRate(t *testing.T) {
	for _, rate := range []string{"5", "0"} {
		t.Run(rate+" MiB/s", func(t *testing.T) {
			f := newRetireFixture(t)
			const size = 10 << 20
			f.big(t, size)
			f.set(t, SettingVerifyAgain, "1")
			f.set(t, SettingMoveRate, rate)
			now := time.Now()
			v := rereader(f, &now)
			v.look = rereadLook
			verifyPass(t, v)
			now = now.AddDate(0, 0, 2)
			began := time.Now()
			read := countedReads(t, 1<<20, nil)
			if rep := verifyPass(t, v); rep.Originals != 1 {
				t.Fatalf("%+v", rep)
			}
			took := time.Since(began)
			if read.of(f.original) != size {
				t.Errorf("%d bytes read", read.of(f.original))
			}
			t.Logf("NUMBER rate %s: %d bytes of the original and a version in %s, %.1f MiB/s", rate, size, took.Round(time.Millisecond),
				float64(size)/(1<<20)/took.Seconds())
			if rate == "5" && took < 1700*time.Millisecond {
				t.Errorf("10 MiB at 5 MiB/s in %s", took)
			}
		})
	}
}

// window is library.move.window of an hour that is not now's.
func shutHours(now time.Time) string {
	from := now.Add(3 * time.Hour)
	return from.Format("15:04") + "-" + from.Add(time.Hour).Format("15:04")
}

// Outside library.move.window nothing is read again; hours that end in a file
// pause it there, and it is read on from there, once.
func TestL_C33_TheReadingRestsOutsideTheHours(t *testing.T) {
	f := newRetireFixture(t)
	f.big(t, 1<<20)
	f.set(t, SettingVerifyAgain, "1")
	now := time.Now()
	v := rereader(f, &now)
	verifyPass(t, v)
	now = now.AddDate(0, 0, 2)
	read := countedReads(t, 64<<10, nil)
	f.set(t, SettingMoveWindow, shutHours(now))
	if rep := verifyPass(t, v); rep.Originals+rep.Verified != 0 || read.parts() != 0 {
		t.Fatalf("outside the hours: %+v, %d parts", rep, read.parts())
	}
	f.set(t, SettingMoveWindow, "")
	var resting, opened time.Time
	var back sync.WaitGroup
	read = countedReads(t, 64<<10, func(path string, n int) {
		if path != f.original || !resting.IsZero() {
			return
		}
		f.set(t, SettingMoveWindow, shutHours(now))
		resting = time.Now()
		back.Add(1)
		go func() {
			defer back.Done()
			time.Sleep(300 * time.Millisecond)
			opened = time.Now()
			f.execSQL(t, `UPDATE com_nalet_katalog_settings SET valuetext = '' WHERE key = $1`, SettingMoveWindow)
		}()
	})
	if rep := verifyPass(t, v); rep.Originals != 1 || rep.Verified != 1 {
		t.Fatalf("%+v", rep)
	}
	back.Wait()
	if n := read.of(f.original); n != 1<<20 {
		t.Errorf("%d bytes of the original read, it has %d", n, 1<<20)
	}
	between := 0
	for _, at := range read.at {
		if at.After(resting.Add(50*time.Millisecond)) && at.Before(opened) {
			between++
		}
	}
	if between != 0 {
		t.Errorf("%d parts read while it rested", between)
	}
	if k := originalOf(t, f, rtSource); k.failed != nil || k.whole == nil {
		t.Errorf("%+v", k)
	}
}

// restAt has the reading of the original by v rest at its first part, for rest,
// and go on once it rested, however quick or slow the machine is.
func restAt(t *testing.T, f *retireFixture, v *Verifier, rest, goOn func()) (*pacedReads, *sync.WaitGroup) {
	t.Helper()
	return restWithin(t, v, 64<<10, func(path string) bool { return path == f.original }, rest, goOn)
}

// restWithin is restAt at the first part of a file that is says, read chunk bytes
// at a time.
func restWithin(t *testing.T, v *Verifier, chunk int, is func(path string) bool, rest, goOn func()) (*pacedReads, *sync.WaitGroup) {
	t.Helper()
	done, back := false, &sync.WaitGroup{}
	// a reading that rests asks for the time at each look, and nothing else asks
	// for it so often
	looks, rested, now := 0, make(chan struct{}), v.now
	v.now = func() time.Time {
		if done {
			if looks++; looks == 50 {
				close(rested)
			}
		}
		return now()
	}
	read := countedReads(t, chunk, func(path string, n int) {
		if !is(path) || done {
			return
		}
		done = true
		rest()
		// it looks before the next part, however quick the first one and rest were
		time.Sleep(2 * v.look)
		back.Add(1)
		go func() {
			defer back.Done()
			select {
			case <-rested:
			case <-time.After(time.Minute): // it did not rest, which the test finds
			}
			goOn()
		}()
	})
	return read, back
}

// moving has a title move, from where it is called on.
func (f *retireFixture) moving(t *testing.T) (over func()) {
	t.Helper()
	f.execSQL(t, `INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state) VALUES ('m', 'another', 'a', 'b', 'copying')`)
	return func() { f.execSQL(t, `UPDATE com_nalet_katalog_storagemoves SET state = 'waiting' WHERE id = 'm'`) }
}

// ready is a fixture with a 1 MiB original that is due again at now.
func readyAgain(t *testing.T) (f *retireFixture, v *Verifier, now *time.Time) {
	t.Helper()
	f = newRetireFixture(t)
	f.big(t, 1<<20)
	f.set(t, SettingVerifyAgain, "1")
	now = new(time.Time)
	*now = time.Now()
	v = rereader(f, now)
	verifyPass(t, v)
	*now = now.AddDate(0, 0, 2)
	return f, v, now
}

// A title that moves goes first: the reading rests, in the middle of a file
// too, and goes on once no title moves.
func TestL_C33_AMoveGoesFirst(t *testing.T) {
	f, v, _ := readyAgain(t)
	var over func()
	var from, to time.Time
	read, back := restAt(t, f, v, func() { over, from = f.moving(t), time.Now() }, func() { to = time.Now(); over() })
	if rep := verifyPass(t, v); rep.Originals != 1 {
		t.Fatalf("%+v", rep)
	}
	ended := time.Now()
	back.Wait()
	if ended.Before(to) {
		t.Fatalf("the reading did not rest while a title moved")
	}
	for _, at := range read.at {
		if at.After(from.Add(50*time.Millisecond)) && at.Before(to) {
			t.Fatalf("a part read while a title moved")
		}
	}
	if n := read.of(f.original); n != 1<<20 {
		t.Errorf("%d bytes read", n)
	}
}

// A file that was written while the reading rested is read from its start.
func TestL_C33_AFileWrittenWhileItRestedIsReadAnew(t *testing.T) {
	f, v, _ := readyAgain(t)
	var over func()
	read, back := restAt(t, f, v, func() { over = f.moving(t) }, func() {
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(f.original, later, later); err != nil {
			t.Error(err)
		}
		over()
	})
	if rep := verifyPass(t, v); rep.Originals != 1 {
		t.Fatalf("%+v", rep)
	}
	back.Wait()
	if n := read.of(f.original); n != 1<<20+64<<10 {
		t.Errorf("%d bytes read", n)
	}
	// and the sum is the file's: nothing of the part read before is in it
	if k := originalOf(t, f, rtSource); k.sum != sumOf(t, f.original) || k.failed != nil {
		t.Errorf("the original: %+v", k)
	}
}

// A version that was never verified is verified while the reading rests.
func TestL_C33_ANewVersionIsVerifiedWhileTheReadingRests(t *testing.T) {
	f, v, _ := readyAgain(t)
	const version = "9e1f2a3b-4c5d-4e6f-9a1b-3c4d5e6f7a8b"
	var over func()
	var there string
	_, back := restAt(t, f, v, func() {
		f.addMovie(t, "7c9d0e1f-2a3b-4c5d-9e0f-1a2b3c4d5e6f", "8d0e1f2a-3b4c-4d5e-8f0a-2b3c4d5e6f7a", version,
			"af2a3b4c-5d6e-4f7a-8b2c-4d5e6f7a8b9c", "Second Film")
		over = f.moving(t)
	}, func() {
		there = verifiedOf(t, f, version)
		over()
	})
	if rep := verifyPass(t, v); rep.Originals < 1 || rep.Verified != 2 {
		t.Fatalf("%+v", rep)
	}
	back.Wait()
	if there == "-" {
		t.Error("the new version waited for the reading that rested")
	}
}

// A service that ends in a file, or once it is read and before that is noted,
// notes nothing of it and reads it from its start the next time.
func TestL_C33_ARestartBeginsTheFileAnew(t *testing.T) {
	for _, when := range []string{"in the file", "before the note"} {
		t.Run(when, func(t *testing.T) {
			f, v, now := readyAgain(t)
			before := originalOf(t, f, rtSource)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var read *pacedReads
			read = countedReads(t, 64<<10, func(path string, _ int) {
				if path == f.original && (when == "in the file" || read.of(path) == 1<<20) {
					cancel()
				}
			})
			if _, err := v.Pass(ctx); err != nil {
				t.Fatal(err)
			}
			if ctx.Err() == nil {
				t.Fatal("the reading was not ended")
			}
			k := originalOf(t, f, rtSource)
			noted := (k.whole == nil) != (before.whole == nil) || k.whole != nil && !k.whole.Equal(*before.whole)
			if k.tries != 0 || k.failed != nil || k.sum != before.sum || noted {
				t.Fatalf("a reading that ended left %+v", k)
			}
			read = countedReads(t, 64<<10, nil)
			if rep := verifyPass(t, rereader(f, now)); rep.Originals != 1 || read.of(f.original) != 1<<20 {
				t.Fatalf("%+v, %d bytes", rep, read.of(f.original))
			}
		})
	}
}

// Two instances read one file at a time, and each once.
func TestL_C33_TwoInstancesReadOnce(t *testing.T) {
	f, v, now := readyAgain(t)
	w := rereader(f, now)
	read := countedReads(t, 64<<10, nil)
	var wg sync.WaitGroup
	for _, x := range []*Verifier{v, w} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := x.Pass(context.Background()); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := read.of(f.original); n != 1<<20 {
		t.Errorf("%d bytes read", n)
	}
}

// dueVersionOnly is a fixture of which the version alone is due to be read again.
func dueVersionOnly(t *testing.T) (*retireFixture, *Verifier) {
	t.Helper()
	f := newRetireFixture(t)
	f.set(t, SettingVerifyAgain, "1")
	now := time.Now()
	v := rereader(f, &now)
	verifyPass(t, v)
	now = now.AddDate(0, 0, 2)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET wholeat = $1`, now)
	return f, v
}

// moveVersion has the fixture's version lie in another folder, on disk and in
// the catalog. With ends, the move under way (moving) ends in the same
// statement: a move writes a title's new folders and that it is done at once.
func (f *retireFixture) moveVersion(t *testing.T, ends bool) {
	t.Helper()
	to := f.versionDir + "-moved"
	if err := os.Rename(f.versionDir, to); err != nil {
		t.Error(err)
	}
	f.execSQL(t, `WITH ended AS (UPDATE com_nalet_katalog_storagemoves SET state = 'waiting' WHERE id = 'm' AND $3::boolean)
		UPDATE com_nalet_katalog_itemversions SET dir = $2 WHERE id = $1`, rtVersion, to, ends)
}

// A version that moved while its reading rested, or while a file of it was
// read, keeps no failure of what was read.
func TestL_C33_AVersionThatMovedWhileItWasReadKeepsNothing(t *testing.T) {
	for _, when := range []string{"while it rested", "while a file was read"} {
		t.Run(when, func(t *testing.T) {
			f, v := dueVersionOnly(t)
			moved := false
			back := &sync.WaitGroup{}
			if when == "while it rested" {
				_, back = restWithin(t, v, 4, func(string) bool { return true }, func() { f.moving(t) }, func() {
					moved = true
					f.moveVersion(t, true)
				})
			} else {
				countedReads(t, 4, func(string, int) {
					if !moved {
						moved = true
						f.moveVersion(t, false)
					}
				})
			}
			rep := verifyPass(t, v)
			back.Wait()
			// the reading stops, and the version is read where it lies now
			if !moved || rep.Left != 0 || rep.Changed != 1 || rep.Verified != 1 {
				t.Fatalf("%+v", rep)
			}
			if k := checkOf(t, f, rtVersion); k.failed != nil || k.tries != 0 {
				t.Errorf("%+v", k)
			}
		})
	}
}

// A version found moved while a title still moves ends the pass, as a move goes
// first: it is read where it lies now once none does.
func TestL_C33_AVersionFoundMovedIsReadOnceNoTitleMoves(t *testing.T) {
	f, v := dueVersionOnly(t)
	var over func()
	countedReads(t, 4, func(string, int) {
		if over == nil {
			over = f.moving(t)
			f.moveVersion(t, false)
		}
	})
	if rep := verifyPass(t, v); over == nil || rep.Changed != 1 || rep.Verified+rep.Left != 0 {
		t.Fatalf("while it moves: %+v", rep)
	}
	over()
	if rep := verifyPass(t, v); rep.Verified != 1 || rep.Changed+rep.Left != 0 {
		t.Errorf("after it: %+v", rep)
	}
	if k := checkOf(t, f, rtVersion); k.failed != nil || k.tries != 0 {
		t.Errorf("%+v", k)
	}
}

// A storage that is away, before a reading, in the middle of one or back right
// after it failed, leaves nothing, and no second title is tried.
func TestL_C33_AStorageThatIsAwayKeepsNothing(t *testing.T) {
	for _, when := range []string{"before the reading", "in the middle of it"} {
		t.Run(when, func(t *testing.T) {
			f, v, _ := readyAgain(t)
			f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET wholeat = now() - interval '10 days'`)
			factstest.On(t, f.st)
			away := f.p.Root + "-away"
			take := func() {
				if err := os.Rename(f.p.Root, away); err != nil {
					t.Fatal(err)
				}
			}
			before := originalOf(t, f, rtSource)
			read := countedReads(t, 64<<10, nil)
			if when == "before the reading" {
				take()
			} else {
				took := false
				read = countedReads(t, 4, func(path string, _ int) {
					if !took && Within(f.versionDir, path) {
						took = true
						take()
					}
				})
				// the version is the longest unchecked
				f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET wholeat = now() - interval '100 days'`)
			}
			rep := verifyPass(t, v)
			if rep.Verified+rep.Left+rep.Originals != 0 {
				t.Fatalf("%+v, %d parts", rep, read.parts())
			}
			if err := os.Rename(away, f.p.Root); err != nil {
				t.Fatal(err)
			}
			if k := originalOf(t, f, rtSource); k.failed != nil || k.tries != before.tries {
				t.Errorf("the original: %+v", k)
			}
			if k := checkOf(t, f, rtVersion); k.failed != nil || k.tries != 0 {
				t.Errorf("the version: %+v", k)
			}
			tells(t, f.st, "while it was away")
			if rep := verifyPass(t, v); rep.Verified != 1 || rep.Originals != 1 {
				t.Errorf("once back: %+v", rep)
			}
		})
	}
}

// A further storage that is away, in each of the ways, before a reading or in
// the middle of one, leaves nothing of the title kept there.
func TestL_C33_AFurtherStorageThatIsAwayKeepsNothing(t *testing.T) {
	for _, when := range []string{"before the reading", "in the middle of it"} {
		t.Run(when, func(t *testing.T) {
			eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
				f := s.retireFixture
				f.set(t, SettingVerifyAgain, "1")
				now := time.Now()
				v := rereader(f, &now)
				verifyPass(t, v)
				now = now.AddDate(0, 0, 2)
				// only what lies on the further storage is due
				f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET wholeat = $2 WHERE item_id <> $1`, ltFilm, now)
				f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET wholeat = $2 WHERE item_id <> $1`, ltFilm, now)
				factstest.On(t, f.st)
				before := originalOf(t, f, ltSource)
				var back func()
				if when == "before the reading" {
					back = take(s.two.Fast)
				} else {
					f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET wholeat = $2 WHERE item_id = $1`, ltFilm, now)
					countedReads(t, 4, func(path string, _ int) {
						if back == nil && Within(s.version, path) {
							back = take(s.two.Fast)
						}
					})
				}
				rep := verifyPass(t, v)
				if back == nil || rep.Verified+rep.Left+rep.Originals != 0 {
					t.Fatalf("%+v, taken %t", rep, back != nil)
				}
				atReread = nil
				back()
				if k := originalOf(t, f, ltSource); k.failed != nil || k.tries != before.tries {
					t.Errorf("the original: %+v", k)
				}
				if k := checkOf(t, f, ltVersion); k.failed != nil || k.tries != 0 {
					t.Errorf("the version: %+v", k)
				}
				tells(t, f.st, "while it was away")
				if rep := verifyPass(t, v); rep.Verified != 1 {
					t.Errorf("once back: %+v", rep)
				}
			})
		})
	}
}

// An original whose row refuses what was found waits in the process's memory:
// it is not read again at once.
func TestL_C33_AnOriginalWhoseRowRefusesItsFailureWaits(t *testing.T) {
	f, v, now := readyAgain(t)
	f.execSQL(t, `CREATE FUNCTION refuses() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'refused'; END $$`)
	f.execSQL(t, `CREATE TRIGGER refuses BEFORE UPDATE ON com_nalet_katalog_itemsources
		FOR EACH ROW EXECUTE FUNCTION refuses()`)
	if err := os.Truncate(f.original, sizeOf(t, f.original)-1); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pass := func() VerifyReport {
		t.Helper()
		rep, err := v.Pass(ctx)
		if err != nil || ctx.Err() != nil {
			t.Fatalf("%+v, %v, %v", rep, err, ctx.Err())
		}
		return rep
	}
	if rep := pass(); rep.Left != 1 || rep.Changed != 0 {
		t.Fatalf("%+v", rep)
	}
	if rep := pass(); rep.Left != 0 || rep.Changed != 0 {
		t.Errorf("read again at once: %+v", rep)
	}
	*now = now.Add(VerifyNewBackoff + time.Minute)
	if rep := pass(); rep.Left != 1 {
		t.Errorf("once its wait is over: %+v", rep)
	}
}

// A check of the records alone noted after the reading began does not leave the
// version due: the reading's note, of every file, stands.
func TestL_C33_ALighterNoteDoesNotLeaveAVersionDue(t *testing.T) {
	f, v, now := readyAgain(t)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2, verifiedlevel = 'chain' WHERE id = $1`,
		rtVersion, now.Add(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rep, err := v.Pass(ctx)
	if err != nil || ctx.Err() != nil || rep.Verified != 1 {
		t.Fatalf("%+v, %v, %v", rep, err, ctx.Err())
	}
	if k := checkOf(t, f, rtVersion); k.level != VerifyFull || k.whole == nil || !k.whole.Equal(now.Truncate(time.Microsecond)) {
		t.Errorf("%+v", k)
	}
}

// A check that began before a later one failed clears nothing.
func TestL_C33_AnOlderCheckClearsNoNewerFailure(t *testing.T) {
	f := newRetireFixture(t)
	ctx := context.Background()
	s := f.source(t, rtSource)
	began := time.Now().Add(-time.Hour)
	if _, kept := keepSourceFailure(ctx, f.st.Pool(), s, time.Now(), &Failure{Sentence: "x", How: HowHash}); !kept {
		t.Fatal("not kept")
	}
	if noted, err := noteSourceWhole(ctx, f.st.Pool(), s, began, "aa"); err != nil || noted {
		t.Fatalf("noted %t %v", noted, err)
	}
	if noted, err := noteSourceWhole(ctx, f.st.Pool(), s, time.Now().Add(time.Second), ""); err != nil || !noted {
		t.Fatalf("noted %t %v", noted, err)
	}
	if k := originalOf(t, f, rtSource); k.failed != nil || k.sum != "" {
		t.Errorf("%+v", k)
	}
}

// A retirement reads an original that has a failed check whole before it goes
// on: it stays as a failed step while it is not the file recorded, and goes once
// it is.
func TestL_C33_ARetirementReadsAFailedOriginalWhole(t *testing.T) {
	f := newRetireFixture(t)
	content, err := os.ReadFile(f.original)
	if err != nil {
		t.Fatal(err)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET keptsha256 = $2 WHERE id = $1`, rtSource, sumOf(t, f.original))
	if _, kept := keepSourceFailure(context.Background(), f.st.Pool(), f.source(t, rtSource), time.Now(),
		&Failure{Sentence: "x", How: HowHash}); !kept {
		t.Fatal("not kept")
	}
	changed := slices.Clone(content)
	changed[len(changed)/2] ^= 1
	librarytest.Write(t, f.original, changed)
	if rep, err := f.r.Pass(context.Background()); rep.Originals != 0 || err == nil {
		t.Fatalf("the pass: %+v, %v", rep, err)
	}
	f.kept(t)
	if step := f.step(t, rtFilm); !strings.Contains(step, "failed") || !strings.Contains(step, "the original stays:") {
		t.Errorf("the step: %s", step)
	}
	if k := originalOf(t, f, rtSource); k.tries != 2 || k.failed == nil {
		t.Errorf("%+v", k)
	}
	librarytest.Write(t, f.original, content)
	f.again(t)
	f.pass(t)
	if s := f.source(t, rtSource); s.State != SourceDeleted || s.FailedAt != nil {
		t.Errorf("once whole: %s %v", s.State, s.FailedAt)
	}
}

// The reading before a deletion that finds the original another keeps that
// failure.
func TestL_C33_TheLastReadingBeforeADeletionKeepsItsFailure(t *testing.T) {
	f, _ := newWholeFixture(t, nil)
	f.recordedBefore(t)
	fi, err := os.Stat(f.original)
	if err != nil {
		t.Fatal(err)
	}
	content, err := os.ReadFile(f.original)
	if err != nil {
		t.Fatal(err)
	}
	// the middle of the file changed, its size, its ends and its time not
	content[len(content)/2] ^= 1
	librarytest.Write(t, f.original, content)
	if err := os.Chtimes(f.original, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	f.passKeeping(t)
	f.kept(t)
	if k := originalOf(t, f, rtSource); k.failed == nil || k.how != HowHash {
		t.Errorf("%+v, step %s", k, f.step(t, rtFilm))
	}
}

// While a kept original of the title has a failed check, nothing of the title
// goes for good.
func TestL_C33_NothingGoesForGoodWhileAnOriginalFailed(t *testing.T) {
	f := newRetireFixture(t)
	f.set(t, SettingTrashGrace, "1h")
	f.pass(t)
	if s := f.source(t, rtSource); s.State != SourceDeleted {
		t.Fatalf("not retired: %s", s.State)
	}
	trashed := f.trashed(t)
	if len(trashed) == 0 {
		t.Fatal("nothing lies in the trash")
	}
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, failedat, failure, retryat)
		VALUES ('second', $1, 'second.mkv', $2, 1, 'present', now(), 'x', now())`, rtFilm, filepath.Join(f.folder, "second.mkv"))
	// the day of the trash is over
	f.r.now = func() time.Time { return time.Now().Add(96 * time.Hour) }
	f.pass(t)
	if now := f.trashed(t); !slices.Equal(now, trashed) {
		t.Errorf("the trash held %q, holds %q", trashed, now)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET failedat = NULL WHERE id = 'second'`)
	f.pass(t)
	if now := f.trashed(t); len(now) != 0 {
		t.Errorf("once whole the trash holds %q", now)
	}
}

// The next one to read is found at once among many.
func TestL_C33_TheNextOneAmong20000Titles(t *testing.T) {
	f := newRetireFixture(t)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_items (id, type, title)
		SELECT 'i' || n, 'movie', 'Title ' || n FROM generate_series(1, 20000) n`)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat, verifiedat,
			verifiedlevel)
		SELECT 'v' || n, 'i' || (CASE WHEN n <= 20000 THEN n ELSE n - 20000 END), '{}',
			CASE WHEN n <= 20000 THEN 'complete' ELSE 'superseded' END, 'p' || n, $1 || n,
			now() - make_interval(mins => n), now() - make_interval(mins => n), 'full'
		FROM generate_series(1, 25000) n`, f.p.Root+"/x/")
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state, recordedat)
		SELECT 's' || n, 'i' || n, 'f.mkv', $1 || n, 1, 'present', now() - make_interval(mins => n)
		FROM generate_series(1, 18000) n`, f.p.Arrivals+"/x/")
	f.execSQL(t, `ANALYZE com_nalet_katalog_itemversions`)
	f.execSQL(t, `ANALYZE com_nalet_katalog_itemsources`)
	f.execSQL(t, `ANALYZE com_nalet_katalog_items`)
	ctx := context.Background()
	set := Defaults()
	set.Layout, set.VerifyAgain = LayoutV2, 30
	for what, days := range map[string]int{"none is due": 0, "all are due": 100} {
		now := time.Now().AddDate(0, 0, days)
		v := rereader(f, &now)
		var took []time.Duration
		for range 20 {
			began := time.Now()
			d, err := v.due(ctx, f.st.Pool(), set)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := v.next(ctx, f.st.Pool()); err != nil {
				t.Fatal(err)
			}
			took = append(took, time.Since(began))
			if (d != nil) != (days > 0) {
				t.Fatalf("%s: %+v", what, d)
			}
		}
		slices.Sort(took)
		// the middle one: a shared machine stalls one now and then
		median := took[len(took)/2]
		t.Logf("NUMBER %s: the next one of 20,000 titles, 25,000 versions and 18,000 originals in %s, %s at most", what,
			median, took[len(took)-1])
		if median > 20*time.Millisecond {
			t.Errorf("%s: %s", what, median)
		}
	}
}
