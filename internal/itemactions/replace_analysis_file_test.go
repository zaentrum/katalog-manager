package itemactions

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/retry"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// With the legacy layout the two files are compared where they lie: one that
// was moved, the old one gone, is taken for another file and analysed again.
func TestAMovedFileWhoseOldOneIsGoneIsAnalysedAgain(t *testing.T) {
	f, b := analysed(t)
	moved := f.write(t, "media/moved/BigBuckBunny_320x180.mp4", 1000) // the old file's bytes
	if err := os.Remove(f.old); err != nil {
		t.Fatal(err)
	}

	if res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: moved}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("the marks: %v, want %v", got, handMarks)
	}
	if got := b.take(); len(got) != 1 {
		t.Errorf("sent %v, want the analyzer told", got)
	}
}

// With the library's v2 layout the old original's source decides: a file of
// its size that holds something else is another file.
func TestWithTheLibraryAFileOfTheSameSizeThatHoldsSomethingElseIsAnotherFile(t *testing.T) {
	f, b := analysed(t)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('l', 'library.layout', 'v2')`)
	f.cfg.LibraryRoot, f.cfg.WorkRoot = f.dir, f.dir+"/.work"
	f.cfg.ArrivalsRoot = f.dir + "/.work/incoming"
	svc := New(f.st, f.cfg, processing.New(f.st.Pool()), nil).WithReencoder(retry.New(f.st, processing.DefaultPolicy(), b, 0))

	cut := f.write(t, ".work/incoming/Bunny (2008).mkv", 1000)
	size, qh1, err := library.QH1(cut)
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'a-bunny'`)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, qh1, state, deletedat)
		VALUES ('s-gone', $1, 'Bunny (2008).mkv', $2, $3, 'deleted', now())`, bunny, size, qh1)
	writeBytes(t, cut, []byte("another cut"))

	if res, err := svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: cut}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if got := marksOf(t, f.st, bunny); !slices.Equal(got, handMarks) {
		t.Errorf("the marks: %v, want %v", got, handMarks)
	}
}

// A file that cannot be read says nothing of what it holds: the file given is
// taken for another, whether it is the old one or the new one that cannot.
func TestAFileThatCannotBeReadIsAnotherFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the superuser reads every file")
	}
	dir := t.TempDir()
	old, cur := filepath.Join(dir, "old.mkv"), filepath.Join(dir, "new.mkv")
	for _, p := range []string{old, cur} {
		if err := os.WriteFile(p, []byte("the same film"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	same := func() bool {
		t.Helper()
		// with the legacy layout the two files alone say it
		got, err := (&Service{}).holdsTheSame(context.Background(), nil, source{path: old}, nil, cur, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if !same() {
		t.Fatal("two files that hold the same are not told so")
	}
	for what, p := range map[string]string{"the old file": old, "the new file": cur} {
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		if same() {
			t.Errorf("%s cannot be read, and the two are taken for the same", what)
		}
		if err := os.Chmod(p, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}
