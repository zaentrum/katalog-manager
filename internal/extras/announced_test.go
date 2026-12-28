package extras

import (
	"context"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// An encoded extra whose packager can't run now is announced to it again once its
// wait is over, by a trigger that is no retry, as often as it takes: it is not
// encoded again, and nothing counts as an attempt or a failure. What waits for its
// storage, or could not be sent, is announced later.
func TestL_C39_AnEncodedExtraIsAnnouncedAgain(t *testing.T) {
	f, two := newStored(t)
	ctx := context.Background()
	x := f.add(t, "fast/.work/extras/trailer.mov")
	f.w.take()
	due := func() {
		t.Helper()
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET nextretryat = now() - interval '1 second'`)
	}
	send := func(when string, want int, is string) map[string]any {
		t.Helper()
		n, err := f.svc.SendDue(ctx)
		sent := f.triggers(t)
		if err != nil || n != want || len(sent) != want {
			t.Errorf("%s: %d are sent, %v, %v; want %d", when, n, sent, err, want)
		}
		if got := line(t, f.st, x.ID); got != is {
			t.Errorf("%s: the extra is %q, want %q", when, got, is)
		}
		return sent[x.ID]
	}
	const waits, announced = "transcoded 1 - retry=true sent=false", "transcoded 1 - retry=false sent=true"

	storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemextras SET state = 'packaging', attempts = 2, failures = 1, dispatchedat = NULL`)
	for range 3 {
		if state, err := f.st.ExtraSentBack(ctx, x.ID, store.ExtraStepPackage, store.WaitsAskAgain); err != nil || state != "transcoded" {
			t.Fatalf("%q, %v", state, err)
		}
		send("not yet due", 0, waits)
		due()
		if tr := send("due", 1, announced); tr["status"] == "retry" || tr["source"] != "reaper" {
			t.Errorf("the trigger is %v", tr)
		}
		send("announced a moment ago", 0, announced)
	}
	if n := storetest.Count(t, f.st, `SELECT attempts FROM com_nalet_katalog_itemextras`); n != 2 {
		t.Errorf("%d attempts, it had 2", n)
	}

	if _, err := f.st.ExtraSentBack(ctx, x.ID, store.ExtraStepPackage, store.WaitsAskAgain); err != nil {
		t.Fatal(err)
	}
	due()
	back := two.Stall(two.Fast)
	send("its storage away", 0, waits)
	back()
	pub := f.svc.pub
	f.svc.pub = refusing{}
	said := send("the bus refuses", 0, waits)
	if n := storetest.Count(t, f.st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE nextretryat > now()`); n != 1 || said != nil {
		t.Errorf("it is not due later")
	}
	f.svc.pub = nil
	due()
	if n, err := f.svc.SendDue(ctx); n != 0 || err != nil || !strings.HasPrefix(line(t, f.st, x.ID), waits) {
		t.Errorf("without a bus: %d, %v, %s", n, err, line(t, f.st, x.ID))
	}
	f.svc.pub = pub
	send("the bus takes it", 1, announced)
}
