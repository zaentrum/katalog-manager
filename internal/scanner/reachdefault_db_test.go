package scanner

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The default folder's state outside a scan: that of a disk that did not
// answer is that it can't be reached, whatever can be read of it now; else it
// is what a scan would say.
func TestTheDefaultFolderIsReachedOrNotOutsideAScan(t *testing.T) {
	st := storetest.Open(t)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraries (id, name, kind) VALUES ('movies', 'Movies', 'movies')`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, isdefault) VALUES ('d', 'movies', true)`)
	s := New(st, config.Config{}, processing.New(st.Pool()), nil)
	dir := t.TempDir()
	const reached = `SELECT count(*) FROM com_nalet_katalog_libraryfolders
		WHERE id = 'd' AND reachable = ($1::text = '') AND unreachablereason IS NOT DISTINCT FROM NULLIF($1::text, '')`
	for _, c := range []struct {
		dir      string
		answered bool
		why      string
	}{
		{dir, false, "The folder can't be reached."},
		{dir, true, ""},
		{dir + "/gone", true, "The folder can't be reached."},
	} {
		s.ReachDefault(context.Background(), c.dir, c.answered)
		if storetest.Count(t, st, reached, c.why) != 1 {
			t.Errorf("answered %v, %s: not kept as %q", c.answered, c.dir, c.why)
		}
	}
}
