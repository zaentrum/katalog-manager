package library

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"
)

// halfWritten is a journal's file whose next write fails with half of it written.
type halfWritten struct {
	journalFile
	failed bool
}

func (h *halfWritten) Write(b []byte) (int, error) {
	if h.failed {
		return h.journalFile.Write(b)
	}
	h.failed = true
	n, _ := h.journalFile.Write(b[:len(b)/2])
	return n, syscall.ENOSPC
}

// A line of the journal that a failed write left half written is ended before the next,
// by the same process too: it swallows none.
func TestALineHalfWrittenSwallowsNoneAfterIt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "journal.jsonl")
	j, err := OpenJournal(path, time.Now)
	well(t, err)
	well(t, j.Add(JournalEntry{ItemID: "a", Op: OpUnit, State: StateAdopted}))
	j.f = &halfWritten{journalFile: j.f}
	if err := j.Add(JournalEntry{ItemID: "b", Op: OpUnit, State: StateAdopted}); !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("the write that fails: %v", err)
	}
	well(t, j.Add(JournalEntry{ItemID: "a", Op: OpUnit, State: StateReverted}))
	well(t, j.Add(JournalEntry{ItemID: "c", Op: OpUnit, State: StateAdopted}))
	said := j.items()
	well(t, j.Close())
	j, err = OpenJournal(path, time.Now)
	well(t, err)
	defer j.Close()
	for what, items := range map[string]map[string]*itemJournal{"the one that wrote it": said, "read again": j.items()} {
		if items["a"].state() != StateReverted || items["b"].state() != "" || items["c"].state() != StateAdopted {
			t.Errorf("%s: a %q, b %q, c %q", what, items["a"].state(), items["b"].state(), items["c"].state())
		}
	}
}

// A journal that can't be read to its end is an error, not what was read of it: who asks
// it for an old package leaves that.
func TestAJournalThatCannotBeReadIsNoJournal(t *testing.T) {
	line := `{"seq":1,"itemId":"a","op":"unit","state":"adopted"}` + "\n"
	for name, read := range map[string]string{"after a line": line, "in a line": line + line[:20]} {
		j := &Journal{}
		if err := j.read(io.MultiReader(strings.NewReader(read), iotest.ErrReader(syscall.EIO), strings.NewReader(line))); !errors.Is(err, syscall.EIO) {
			t.Errorf("%s: %v", name, err)
		}
	}
	f := newMigrationFixture(t)
	well(t, os.MkdirAll(filepath.Join(f.runDir, "journal.jsonl"), 0o775)) // opens, and gives no byte
	if stays, why := putBackByARevert(f.p, mgGone); !stays || !strings.Contains(why, "journal.jsonl") {
		t.Errorf("an old package stays %v, %q", stays, why)
	}
}
