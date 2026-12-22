package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change R.C20 of the specification: a file with several names takes its
// room once.

// A scan records which file each name of a file with several is, so that
// what the library takes counts it once; a name given another file since is
// counted on its own again, and a file of one name gets no row.
func TestRC20AScanRecordsTheNamesOfOneFile(t *testing.T) {
	st := storetest.Open(t)
	f := newLegacy(t, st)
	first := f.write(t, "A Film (2001).mkv")
	other := filepath.Join(f.root, "again", "Another Name (2001).mkv")
	if err := os.MkdirAll(filepath.Dir(other), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(first, other); err != nil {
		t.Fatal(err)
	}
	alone := f.write(t, "Alone (2002).mkv")
	linked := int64(len("A Film (2001).mkv"))
	single := int64(len("Alone (2002).mkv"))

	takes := func(want int64) {
		t.Helper()
		got, err := st.LibraryStorage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if got.OriginalsBytes != want {
			t.Errorf("the originals take %d, want %d", got.OriginalsBytes, want)
		}
	}
	recorded := func(path string) int {
		t.Helper()
		return storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_filelinks WHERE path = $1`, path)
	}

	if res := f.scan(t); res.itemsInserted != 3 {
		t.Fatalf("the scan made %d titles, want 3", res.itemsInserted)
	}
	if recorded(first) != 1 || recorded(other) != 1 || recorded(alone) != 0 {
		t.Errorf("recorded: %d, %d and %d of one name", recorded(first), recorded(other), recorded(alone))
	}
	takes(linked + single)

	// A second scan finds the names as they were and writes nothing.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_filelinks SET seenat = '2000-01-01'`)
	f.scan(t)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_filelinks WHERE seenat = '2000-01-01'`); n != 2 {
		t.Errorf("a second scan left %d rows as they were, want 2", n)
	}
	takes(linked + single)

	// One of the names is given another file of the same size: its row says
	// so, and each is counted.
	if err := os.Remove(other); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("A Film (2001).mkv"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.scan(t)
	takes(2*linked + single)
}
