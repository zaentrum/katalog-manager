package retry

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
)

// rooms answers what each title waits for, and notes who was asked for.
type rooms struct {
	away, full map[string]bool
	asked      []string
}

func (r *rooms) Waiting(_ context.Context, id string) (bool, error) { return r.away[id], nil }

func (r *rooms) StepRoom(_ context.Context, id string) (string, string, error) {
	r.asked = append(r.asked, id)
	step := map[string]string{"m2": "package"}[id]
	if step == "" {
		step = "transcode"
	}
	if r.full[id] {
		return step, "no-room", nil
	}
	return step, "", nil
}

// The steps that waited for room are sent once it is there, the oldest first
// and no attempt counted; one whose worker asked a moment ago is its worker's,
// and a storage that is away is asked for nothing.
func TestL_C22_WhatWaitsForRoomIsSentOldestFirst(t *testing.T) {
	st := catalog(t)
	b := &bus{}
	r := &rooms{away: map[string]bool{"s1": true}, full: map[string]bool{"e1": true}}
	s := newService(t, st, b).WithRooms(r)
	long := `dispatchedat = NULL, modifiedat = localtimestamp - interval '11 minutes', `
	put(t, st, "m1", "transcode", "pending", long+`details = 'waits_for=no-room', createdat = localtimestamp - interval '1 hour'`)
	put(t, st, "m2", "package", "pending", long+`details = 'waits_for=storage-away', createdat = localtimestamp - interval '2 hours'`)
	put(t, st, "e1", "transcode", "pending", long+`details = 'waits_for=no-room', createdat = localtimestamp - interval '3 hours'`)
	put(t, st, "s1", "transcode", "pending", long+`details = 'waits_for=storage-away', createdat = localtimestamp - interval '4 hours'`)
	if _, sent, err := s.Sweep(context.Background()); err != nil || sent != 2 {
		t.Fatalf("the sweep sent %d, %v", sent, err)
	}
	if want := []string{"e1", "m2", "m1"}; !slices.Equal(r.asked, want) {
		t.Errorf("room was asked for %v, want %v", r.asked, want)
	}
	got := strings.Join(b.take(), "\n")
	for _, want := range []string{events.TopicAnalyzed + " m1 transcode", events.TopicTranscoded + " m2 package"} {
		if !strings.Contains(got, want) {
			t.Errorf("sent\n%s\nwithout %s", got, want)
		}
	}
	for item, want := range map[string]string{"m1": "transcode true", "m2": "package true", "e1": "transcode false", "s1": "transcode false"} {
		step, isSent, _ := strings.Cut(want, " ")
		if line := state(t, st, item, step); line != "pending 0 error=- last=- retry=false sent="+isSent {
			t.Errorf("%s %s", item, line)
		}
	}
	// Its worker waits, and asks by itself.
	r.full = nil
	put(t, st, "m1", "package", "pending", `details = 'waits_for=no-room'`)
	r.asked = nil
	if _, _, err := s.Sweep(context.Background()); err != nil || slices.Contains(r.asked, "m1") {
		t.Errorf("room was asked for %v, %v", r.asked, err)
	}
}
