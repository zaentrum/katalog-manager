package filecontents

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A record whose read does not come back, as of a share that hangs, is a named
// pipe nobody writes.
func hung(t *testing.T, name string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func healthy(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "package.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func unendedReads() int {
	mu.Lock()
	defer mu.Unlock()
	return begun
}

// until waits for what is so.
func until(t *testing.T, what string, so func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !so(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not so: " + what)
		}
	}
}

// release lets the reads that hang on the pipes end.
func release(t *testing.T, paths []string) {
	t.Helper()
	until(t, "every read has ended", func() bool {
		for _, p := range paths {
			if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = w.Close()
			}
		}
		return unendedReads() == 0
	})
}

func limit(t *testing.T, d time.Duration) {
	t.Helper()
	was := Limit
	Limit = d
	t.Cleanup(func() { Limit = was })
}

func readsIn(path string, d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, err := Read(ctx, path)
	return err
}

func TestK_C43_ARecordOverTheSizeIsNotRead(t *testing.T) {
	was := MaxSize
	MaxSize = 2
	defer func() { MaxSize = was }()
	path := healthy(t)
	if data, err := Read(context.Background(), path); string(data) != "{}" || err != nil {
		t.Errorf("at the size: %q %v", data, err)
	}
	MaxSize = 1
	if data, err := Read(context.Background(), path); data != nil || !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the size: %q %v", data, err)
	}
}

func TestK_C43_APathIsReadOnceAtATime(t *testing.T) {
	limit(t, 10*time.Second)
	path := hung(t, "source.json")
	got := make(chan string, atOnce)
	for range atOnce {
		go func() {
			data, err := Read(context.Background(), path)
			got <- fmt.Sprintf("%s %v", data, err)
		}()
	}
	until(t, "all of them wait for one read", func() bool {
		mu.Lock()
		defer mu.Unlock()
		r := readings[path]
		return r != nil && r.waiters == atOnce && r.begun
	})
	defer release(t, []string{path})
	if n := unendedReads(); n != 1 {
		t.Errorf("%d reads of one path", n)
	}
	// the other places are free
	if err := readsIn(healthy(t), time.Second); err != nil {
		t.Errorf("a healthy record beside it: %v", err)
	}
	// each waits within its own limit
	if err := readsIn(path, 20*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one with less time: %v", err)
	}
	w, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString("x"); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	for range atOnce {
		if a := <-got; a != "x <nil>" {
			t.Errorf("a waiter was answered %q", a)
		}
	}
}

func TestK_C43_EightRecordsAreReadAtOnce(t *testing.T) {
	limit(t, 5*time.Second)
	var paths []string
	for range atOnce {
		path := hung(t, "source.json")
		paths = append(paths, path)
		go func() { _, _ = Read(context.Background(), path) }()
	}
	defer release(t, paths)
	until(t, "eight reads have begun", func() bool { return unendedReads() == atOnce })
	if atOnce != 8 {
		t.Errorf("%d at once", atOnce)
	}
	if err := readsIn(healthy(t), 100*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a ninth began beside eight: %v", err)
	}
}

func TestK_C43_AReadPastItsLimitGivesItsPlaceBack(t *testing.T) {
	limit(t, 50*time.Millisecond)
	var paths []string
	answers := make(chan error, atOnce)
	for range atOnce {
		path := hung(t, "source.json")
		paths = append(paths, path)
		go func() {
			_, err := Read(context.Background(), path)
			answers <- err
		}()
	}
	defer release(t, paths)
	for range atOnce {
		if err := <-answers; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("a hung record: %v", err)
		}
	}
	if err := readsIn(healthy(t), time.Second); err != nil {
		t.Errorf("after eight past their limit: %v", err)
	}
	// they are counted until they end
	if n := unendedReads(); n != atOnce {
		t.Errorf("%d reads counted", n)
	}
}

func TestK_C43_NoMoreThanSixtyFourReadsAreLeftUnended(t *testing.T) {
	limit(t, 20*time.Millisecond)
	var paths []string
	defer func() { release(t, paths) }()
	for unendedReads() < 64 && len(paths) < 200 {
		paths = append(paths, hung(t, "source.json"))
		_, _ = Read(context.Background(), paths[len(paths)-1])
	}
	if n := unendedReads(); n != 64 {
		t.Fatalf("%d reads unended", n)
	}
	Limit = 10 * time.Second
	start := time.Now()
	if err := readsIn(healthy(t), 10*time.Second); !errors.Is(err, ErrHanging) {
		t.Errorf("with 64 unended: %v", err)
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("the answer took %v", took)
	}
	release(t, paths)
	if err := readsIn(healthy(t), time.Second); err != nil {
		t.Errorf("after they ended: %v", err)
	}
}
