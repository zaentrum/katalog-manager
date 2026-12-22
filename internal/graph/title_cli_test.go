package graph

import (
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// K.C28: updateItem takes a blank title as not given: the title is kept, and
// what else the input holds is written.
func TestABlankTitleKeepsTheTitle_K_C28(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	for _, blank := range []string{``, `   `, `\t\n`} {
		got := query(t, st, `mutation { updateItem(id: "m1", input: {title: "`+blank+`", tagline: "kept", metadataLocked: true}) { title tagline metadataLocked } }`)
		if !strings.Contains(got, `"title":"Sintel","tagline":"kept","metadataLocked":true`) {
			t.Errorf("a title of %q: %s", blank, got)
		}
	}
	if got := query(t, st, `mutation { updateItem(id: "m1", input: {title: "Sintel, restored"}) { title } }`); !strings.Contains(got, "Sintel, restored") {
		t.Errorf("a title given: %s", got)
	}
}

// K.C28: reencodeItem says what became of a re-encode as the console does.
func TestTheOutcomeOfAReencode_K_C28(t *testing.T) {
	for _, c := range []struct {
		reencoded, busy, notSent int32
		want                     string
	}{
		{1, 0, 0, "started"}, {2, 1, 0, "partly"}, {2, 0, 1, "partly"}, {1, 1, 1, "partly"},
		{0, 1, 0, "none"}, {0, 0, 1, "none"}, {0, 0, 0, "none"},
	} {
		r := &reencodeResultResolver{m: ReencodeResult{Reencoded: c.reencoded, Busy: c.busy, NotSent: c.notSent}}
		if got := r.Outcome(); got != c.want {
			t.Errorf("%d encoded again, %d busy, %d not sent: %q, want %q", c.reencoded, c.busy, c.notSent, got, c.want)
		}
	}
}
