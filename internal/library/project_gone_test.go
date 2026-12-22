package library

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A deleted person's folder that cannot be looked at is not passed over: a
// later deletion does not take the log's cursor past it, and it goes once it
// can be read again.
func TestADeletedPersonsFolderThatCannotBeReadIsNotPassedOver(t *testing.T) {
	c := newRetryCatalog(t)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, c.st, `DELETE FROM com_nalet_katalog_people WHERE id IN ($1, $2)`, fxCy, fxBen)
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby, deletedat) VALUES
		($1, 'person', 'Cy', 'test', '2026-09-10 10:00:00'), ($2, 'person', 'Ben', 'test', '2026-09-10 11:00:00')`, fxCy, fxBen)
	// The folder over Cy's is a file for a while.
	over := filepath.Dir(c.paths.PersonDir(fxCy))
	if over == filepath.Dir(c.paths.PersonDir(fxBen)) {
		t.Fatal("Cy and Ben share a folder: the test needs them apart")
	}
	moveTo(t, over, over+".away")
	if err := os.WriteFile(over, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.pass(t); err == nil {
		t.Error("a pass that cannot look at a deleted person's folder says nothing")
	}
	if _, err := os.Stat(c.paths.PersonDir(fxBen)); !os.IsNotExist(err) {
		t.Errorf("the folder of the person deleted after it: %v", err)
	}
	if err := os.Remove(over); err != nil {
		t.Fatal(err)
	}
	moveTo(t, over+".away", over)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{fxCy, fxBen} {
		if _, err := os.Stat(c.paths.PersonDir(id)); !os.IsNotExist(err) {
			t.Errorf("the deleted person %s's folder: %v", id, err)
		}
	}
}
