package moves

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// The folder a move left behind may be the only whole copy of a title whose
// check failed since: it stays, the failure kept before it left its place or
// right before its files go, and goes once the version was found whole again.
func TestK_C12_TheOldFolderStaysWhileACheckFailed(t *testing.T) {
	for _, when := range []string{"leaving", "about to delete"} {
		t.Run(when, func(t *testing.T) {
			w := newWorld(t)
			w.movie(film)
			w.order(film, "fast")
			w.pass()
			w.later(Kept + time.Hour)
			failed := false
			w.s.at = func(step string) {
				if step != when || failed {
					return
				}
				failed = true
				var id, dir string
				must(t, w.st.Pool().QueryRow(context.Background(), `SELECT id, dir FROM com_nalet_katalog_itemversions`).Scan(&id, &dir))
				if _, kept := library.KeepFailure(context.Background(), w.st.Pool(), id, dir, "", time.Now(),
					&library.Failure{Sentence: "its chain does not hold: a segment is another"}); !kept {
					t.Fatal("the failure was not kept")
				}
			}
			w.pass()
			if !failed {
				t.Fatalf("the old folder did not come to %q", when)
			}
			if w.count(`SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE state = 'moved'`) != 1 {
				t.Fatal("the move is over")
			}
			old := folder(film, "")
			there := len(w.files(w.two.Media+"/"+old)) + len(w.trash(w.two.Media))
			if there == 0 {
				t.Fatal("nothing of the old folder is left")
			}
			time.Sleep(2 * time.Millisecond)
			w.exec(`UPDATE com_nalet_katalog_itemversions SET verifiedat = $1, verifiedlevel = 'full'`, time.Now())
			w.pass()
			w.pass()
			if left := len(w.files(w.two.Media+"/"+old)) + len(w.trash(w.two.Media)); left != 0 {
				t.Errorf("found whole, %d files of the old folder are left", left)
			}
		})
	}
}
