package retry

import (
	"context"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Of the steps that waited for a volume one of a title whose storage is away is not
// sent, nor one that reads an original the title has no more.
func TestL_C39_AStepThatWaitedForAVolumeNeedsItsTitlesFile(t *testing.T) {
	const waited = `modifiedat = localtimestamp - interval '11 minutes', attempts = 0, details = 'waits_for=not-mounted:fast'`
	const unsent, wasSent = "pending 0 error=- last=- retry=false sent=false", "pending 0 error=- last=- retry=false sent=true"
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			st, s, b, two := stored(t)
			for _, item := range []string{"m1", "m2"} {
				put(t, st, item, "transcode", "pending", waited)
			}
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE item_id = 'm2'`)
			holds := func(when string, sent int, m1, m2 string) {
				t.Helper()
				if n, err := s.sendUnmounted(context.Background()); err != nil || n != sent || len(b.take()) != sent {
					t.Errorf("%s: %d are sent, %v; want %d", when, n, err, sent)
				}
				if a, c := state(t, st, "m1", "transcode"), state(t, st, "m2", "transcode"); a != m1 || c != m2 {
					t.Errorf("%s: %s, and %s", when, a, c)
				}
			}
			back := way.Take(t, two, two.Fast)
			holds("the one away, the other's original gone", 0, unsent, unsent)
			back()
			holds("the storage back", 1, wasSent, unsent)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemsources SET state = 'present' WHERE item_id = 'm2'`)
			holds("the original there", 1, wasSent, wasSent)
		})
	}
}

// A step whose worker lacks the title's volume is sent again once it was not heard
// of for a while, as often as it takes, with one storage as with two; one heard of
// lately, one at a worker and one that waits for something else are left. What the
// step said besides is kept.
func TestL_C39_AStepThatWaitedForAVolumeIsSentAgain(t *testing.T) {
	const longAgo = `modifiedat = localtimestamp - interval '11 minutes', attempts = 0, details = `
	for name, open := range map[string]func(*testing.T) (*store.Store, *Service, *bus){
		"one storage": func(t *testing.T) (*store.Store, *Service, *bus) {
			st, b := catalog(t), &bus{}
			return st, newService(t, st, b), b
		},
		"two storages": func(t *testing.T) (*store.Store, *Service, *bus) { st, s, b, _ := stored(t); return st, s, b },
	} {
		t.Run(name, func(t *testing.T) {
			st, s, b := open(t)
			put(t, st, "m1", "transcode", "pending", longAgo+`'waits_for=not-mounted:fast'`)
			put(t, st, "m2", "package", "pending", longAgo+`'waits_for=not-mounted:fast; an encode'`)
			put(t, st, "e1", "chapter", "pending", longAgo+`'waits_for=not-mounted:fast'`)
			put(t, st, "e1", "subtitle", "pending", `attempts = 0, details = 'waits_for=not-mounted:fast'`)
			put(t, st, "e1", "scan", "done", ``)
			put(t, st, "s1", "tmdb", "pending", longAgo+`'waits_for=permission'`)
			for round := range 3 {
				_, sent := sweep(t, s, b)
				if len(sent) != 3 {
					t.Fatalf("round %d sent %v, want the transcode, the package and the analysis", round, sent)
				}
				for item, step := range map[string]string{"m1": "transcode", "m2": "package", "e1": "chapter"} {
					if got := state(t, st, item, step); got != "pending 0 error=- last=- retry=false sent=true" {
						t.Errorf("%s %s: %s", item, step, got)
					}
				}
				var details string
				if err := st.Pool().QueryRow(context.Background(), `SELECT string_agg(COALESCE(details, '-'), ',' ORDER BY item_id)
					FROM com_nalet_katalog_itemprocessingsteps WHERE dispatchedat IS NOT NULL`).Scan(&details); err != nil || details != "-,-,an encode" {
					t.Errorf("they say %q, %v", details, err)
				}
				if _, sent := sweep(t, s, b); len(sent) != 0 {
					t.Errorf("sent twice: %v", sent)
				}
				if got := state(t, st, "e1", "subtitle"); got != "pending 0 error=- last=- retry=false sent=false" {
					t.Errorf("heard of lately: %s", got)
				}
				// its worker lacks it still
				storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET dispatchedat = NULL, `+
					`modifiedat = localtimestamp - interval '11 minutes', details = CASE item_id WHEN 'm2' THEN 'waits_for=not-mounted:fast; an encode'
						ELSE 'waits_for=not-mounted:fast' END WHERE dispatchedat IS NOT NULL`)
			}
		})
	}
}
