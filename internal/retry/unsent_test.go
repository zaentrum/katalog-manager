package retry

import (
	"context"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// episodeWithFile is an episode of s1 with a file at path.
func episodeWithFile(t *testing.T, st *store.Store, id, path string) {
	t.Helper()
	storetest.AddItem(t, st, id, "episode", id, "s1")
	if path != "" {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('a-' || $1::varchar, $1::varchar, $2, true)`, id, path)
	}
}

const longAgo = "modifiedat = localtimestamp - interval '7 hours'"

// The sweep sends a step a reset left waiting and unsent hours ago, and
// nothing that waits unsent for another reason.
func TestTheSweepSendsWhatAResetLeftUnsent(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	for _, id := range []string{"reset", "fresh", "queued", "covered", "retired", "chain"} {
		episodeWithFile(t, st, id, "/media/"+id+".mkv")
	}
	episodeWithFile(t, st, "disc", "/media/disc.iso")
	episodeWithFile(t, st, "nofile", "")
	storetest.AddItem(t, st, "film", "movie", "A Film", "")
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
		VALUES ('a-film', 'film', '/media/film.mkv', true)`)
	for _, id := range []string{"reset", "covered", "retired", "disc", "nofile", "film"} {
		put(t, st, id, "silence", "pending", longAgo)
	}
	put(t, st, "fresh", "silence", "pending", "")
	put(t, st, "queued", "silence", "pending", longAgo+", attempts = 0")
	for _, step := range []string{"tmdb", "transcode", "package"} {
		put(t, st, "chain", step, "pending", longAgo)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'reset' WHERE id = 'covered'`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state, retireeventid)
		VALUES ('src', 'retired', 'retired.mkv', 1, 'retiring', 'ev-1')`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = 'src' WHERE item_id = 'retired'`)

	b := &bus{}
	s := newService(t, st, b)
	for pass := 1; pass <= 2; pass++ {
		if _, _, err := s.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := b.take()
		var want []string
		if pass == 1 {
			want = []string{events.TopicEnriched + " reset analyze retry retry episode"}
		}
		if !slices.Equal(got, want) {
			t.Errorf("pass %d sent %q, want %q", pass, got, want)
		}
	}
	if got := state(t, st, "reset", "silence"); got != "pending 0 error=- last=- retry=false sent=true" {
		t.Errorf("the step sent: %s", got)
	}
}

// K.C49: the marks of a title that got another match are looked up again: the
// next sweep sends the step, once, a movie's too, and none of a title the
// analyzer can't read.
func TestKC49TheSweepSendsTheLookUpOfAnotherMatchsMarks(t *testing.T) {
	st := storetest.Open(t)
	const again = "details = 'new match'"
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	episodeWithFile(t, st, "episode", "/media/episode.mkv")
	for _, id := range []string{"film", "waits", "nofile", "disc"} {
		storetest.AddItem(t, st, id, "movie", "A Film", "")
	}
	for id, path := range map[string]string{"film": "/media/film.mkv", "waits": "/media/waits.mkv", "disc": "/media/disc.iso"} {
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('a-' || $1::varchar, $1::varchar, $2, true)`, id, path)
	}
	for _, id := range []string{"episode", "film", "nofile", "disc"} {
		put(t, st, id, "tidb", "pending", again)
	}
	put(t, st, "waits", "tidb", "pending", "")
	put(t, st, "waits", "silence", "pending", again)

	b := &bus{}
	s := newService(t, st, b)
	for pass := 1; pass <= 2; pass++ {
		if _, _, err := s.Sweep(context.Background()); err != nil {
			t.Fatal(err)
		}
		got := b.take()
		slices.Sort(got)
		var want []string
		if pass == 1 {
			want = []string{events.TopicEnriched + " episode analyze retry retry episode",
				events.TopicEnriched + " film analyze retry retry movie"}
		}
		if !slices.Equal(got, want) {
			t.Errorf("pass %d sent %q, want %q", pass, got, want)
		}
	}
}

// A step is noted as sent only when its event went; and a sent event that
// is lost is sent again, once the reaper takes it for failed.
func TestAResetStepIsNotedOnlyWhenSentAndALostOneGoesAgain(t *testing.T) {
	st := storetest.Open(t)
	storetest.AddItem(t, st, "s1", "series", "A Series", "")
	episodeWithFile(t, st, "ok", "/media/ok.mkv")
	episodeWithFile(t, st, "refused", "/media/refused.mkv")
	put(t, st, "ok", "silence", "pending", "")
	put(t, st, "refused", "silence", "pending", "")
	b := &bus{refuse: map[string]bool{"refused": true}}
	s := newService(t, st, b)
	ctx := context.Background()

	n, err := s.SendReset(ctx, []string{"ok", "refused"})
	if n != 1 || err == nil {
		t.Errorf("SendReset = %d, %v; want 1 and why one did not go", n, err)
	}
	if got := state(t, st, "refused", "silence"); got != "failed 0 error=the retry could not be sent: broker: not the leader "+
		"last=- retry=true sent=false" {
		t.Errorf("the step not sent: %s", got)
	}
	b.take()

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET dispatchedat = now() - interval '3 hours' WHERE item_id = 'ok'`)
	if reaped, _, err := s.Sweep(ctx); err != nil || reaped != 1 {
		t.Fatalf("Sweep reaped %d, %v", reaped, err)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemprocessingsteps SET nextretryat = now() - interval '1 second' WHERE item_id = 'ok'`)
	if _, _, err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{events.TopicEnriched + " ok analyze retry retry episode"}
	if got := b.take(); !slices.Equal(got, want) {
		t.Errorf("the lost event: sent %q, want %q", got, want)
	}
}
