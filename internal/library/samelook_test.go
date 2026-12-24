package library

import (
	"os"
	"path/filepath"
	"testing"
)

// The original a retirement asked about is the one it deletes: one written over
// since, its size and its time set back, is another.
func TestAnOriginalWrittenOverAfterItWasReadIsAnother(t *testing.T) {
	original := filepath.Join(t.TempDir(), "original.mkv")
	if err := os.WriteFile(original, []byte("the original"), 0o644); err != nil {
		t.Fatal(err)
	}
	seen, err := os.Lstat(original)
	if err != nil {
		t.Fatal(err)
	}
	if !sameLook(original, seen) {
		t.Fatal("an original nobody touched is not the one that was read")
	}
	if err := os.WriteFile(original, []byte("the 0riginal"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(original, seen.ModTime(), seen.ModTime()); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(original); err != nil || fi.Size() != seen.Size() || !fi.ModTime().Equal(seen.ModTime()) {
		t.Fatal("the test sets its size and its time back")
	}
	if sameLook(original, seen) {
		t.Error("one written over in its place, its size and its time set back, passes for the one that was read")
	}
}
