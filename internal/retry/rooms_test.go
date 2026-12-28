package retry

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// On a storage the oldest goes first, however little a younger one needs, one
// that asks for the first time last of all; the other storage is not held up. A
// step that can't be sent holds up none.
func TestL_C22_ALargeTitleIsNotPassedBySmallOnes(t *testing.T) {
	st := storetest.Open(t)
	dir := t.TempDir()
	cfg := config.Config{LibraryRoot: dir + "/media", WorkRoot: dir + "/media/.work", ArrivalsRoot: dir + "/media/.work/incoming"}
	two := storagetest.New(t, st, &cfg, dir+"/fast")
	b := &bus{}
	room := storageops.New(st, cfg)
	s := newService(t, st, b).WithRooms(room)
	ctx := context.Background()
	add := func(id, on string, gigabytes int64, waits string) {
		t.Helper()
		storetest.AddItem(t, st, id, "movie", id, "")
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = NULLIF($1, '') WHERE id = $2`, on, id)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, sizebytes, isprimary, kind)
			VALUES ('a-' || $1::text, $1, '/' || $1::text, $2, true, 'primary')`, id, gigabytes*storagetest.GB)
		put(t, st, id, "chapter", "done", "")
		put(t, st, id, "transcode", "pending", waits)
	}
	waits := func(hours string) string {
		return `details = 'waits_for=no-room', dispatchedat = NULL, modifiedat = localtimestamp - interval '11 minutes',
			createdat = localtimestamp - interval '` + hours + ` hours'`
	}
	add("large", storagetest.FastID, 100, waits("5"))
	add("small1", storagetest.FastID, 1, waits("4"))
	add("small2", storagetest.FastID, 1, waits("3"))
	add("small3", storagetest.FastID, 1, waits("2"))
	add("fresh", storagetest.FastID, 1, "")
	add("other", "", 1, waits("1"))
	asks := func(when string, want map[string]string) {
		t.Helper()
		for id, w := range want {
			if step, got, err := room.StepRoom(ctx, id); step != "transcode" || got != w || err != nil {
				t.Errorf("%s: %s of %s waits for %q, %v; want %q", when, step, id, got, err, w)
			}
		}
	}
	sweep := func(when, want string) {
		t.Helper()
		if _, _, err := s.Sweep(ctx); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, line := range b.take() {
			got = append(got, strings.Fields(line)[1])
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%s: sent are %v, want %s", when, got, want)
		}
	}
	// 5 % of 1000 GB stay free: 150 GB are left to give, the large one needs 200.
	two.Room(two.Fast, 1000*storagetest.GB, 200*storagetest.GB)
	asks("without room for the large one", map[string]string{"large": "no-room", "small1": "no-room", "small3": "no-room", "fresh": "no-room"})
	sweep("without room for the large one", "other")
	// Its worker asked a moment ago, and asks again itself: it is before the others still.
	two.Room(two.Fast, 1000*storagetest.GB, 253*storagetest.GB)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET modifiedat = localtimestamp WHERE item_id = 'large'`)
	sweep("while the large one's worker asks", "")
	// 203 GB: the large one, and one small.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET modifiedat = localtimestamp - interval '11 minutes' WHERE item_id = 'large'`)
	sweep("with room for the large one", "large small1")
	asks("with room for one more", map[string]string{"large": "", "small1": "", "small2": "no-room", "fresh": "no-room"})
	// The next in the line lost its original: it can't be sent, and is passed.
	two.Room(two.Fast, 1000*storagetest.GB, 255*storagetest.GB)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET path = '/small2.iso' WHERE item_id = 'small2'`)
	sweep("with one that can't be sent", "small3")
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storageplaces WHERE item_id = 'small2'`); n != 0 {
		t.Error("room is promised to the one that can't be sent")
	}
	two.Room(two.Fast, 1000*storagetest.GB, 400*storagetest.GB)
	asks("with none that waits", map[string]string{"fresh": ""})
}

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
	// s1 is kept on one storage and e1 on another, m1 and m2 on the first.
	for i, id := range []string{"s1", "e1"} {
		on := []string{"slow", "fast"}[i]
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull) VALUES ($1, $1, false, 5, 'wait')`, on)
		storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id = $2`, on, id)
	}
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
