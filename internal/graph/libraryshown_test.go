package graph

import (
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// The line under a deleted original names what its row says of its deletion: that its
// file did not lie in the trash then.
func TestTheLineOfADeletedOriginalSaysWhereItWasNot(t *testing.T) {
	when, says := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC), library.NotInTheTrash
	for _, c := range []struct {
		at   *time.Time
		says *string
		want string
	}{
		{&when, nil, "24 Dec 2026"},
		{&when, &says, "24 Dec 2026 · file: not in the trash when its deletion was noted"},
		{nil, &says, "file: not in the trash when its deletion was noted"},
	} {
		r := &librarySourceResolver{m: &library.Source{State: library.SourceDeleted, DeletedAt: c.at, Error: c.says}}
		if r.StateName() != "deleted" || r.StateLine() == nil || *r.StateLine() != c.want {
			t.Errorf("%s, %v; want deleted, %q", r.StateName(), r.StateLine(), c.want)
		}
	}
}
