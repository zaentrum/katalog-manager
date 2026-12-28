package retry

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// stored is catalog with a second storage, which keeps m1 and e1; m2 is on the
// first. Each has its original where it arrived.
func stored(t *testing.T) (*store.Store, *Service, *bus, *storagetest.Two) {
	t.Helper()
	st, dir := catalog(t), t.TempDir()
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_settings (id, key, valuetext) VALUES ('layout', 'library.layout', 'v2')`)
	cfg := config.Config{NFSRoot: dir + "/old", PackagesRoot: dir + "/packages", LibraryRoot: dir + "/media",
		WorkRoot: dir + "/media/.work", ArrivalsRoot: dir + "/media/.work/incoming", ExtrasRoot: dir + "/media/.work/extras"}
	two := storagetest.New(t, st, &cfg, dir+"/fast")
	for item, root := range map[string]string{"m1": two.Fast, "e1": two.Fast, "m2": two.Media} {
		path := filepath.Join(root, ".work/incoming", item+".mkv")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("the original of "+item), 0o644); err != nil {
			t.Fatal(err)
		}
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
			VALUES ('src-' || $1::text, $1::text, $1::text || '.mkv', $2, 10, 'present')`, item, path)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind, sourceid)
			VALUES ('a-' || $1::text, $1::text, $2, true, 'primary', 'src-' || $1::text)`, item, path)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET storage_id = $1 WHERE id IN ('m1', 'e1')`, storagetest.FastID)
	b := &bus{}
	return st, newService(t, st, b).In(cfg), b, two
}

// sweep is a sweep and what it sent.
func sweep(t *testing.T, s *Service, b *bus) (reaped int, sent []string) {
	t.Helper()
	reaped, _, err := s.Sweep(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return reaped, b.take()
}

// A step of a title on a storage that is away is not sent again, and its
// worker's silence is no failure; what a reset left unsent waits too. Those of
// the other storage go on, and once the storage is back its are sent.
func TestL_C23_NothingIsSentOfATitleOnAnAwayStorage(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			st, s, b, two := stored(t)
			put(t, st, "m1", "transcode", "failed", due)
			put(t, st, "m2", "transcode", "failed", due)
			put(t, st, "e1", "silence", "pending", longAgo)
			silent := "startedat = localtimestamp - interval '9 hours', modifiedat = localtimestamp - interval '9 hours'"
			put(t, st, "m1", "package", "in_progress", silent)
			put(t, st, "m2", "package", "in_progress", silent)
			back := way.Take(t, two, two.Fast)
			reaped, sent := sweep(t, s, b)
			if want := []string{events.TopicAnalyzed + " m2 transcode retry retry movie"}; reaped != 1 || !slices.Equal(sent, want) {
				t.Errorf("%d were reaped and %q sent, want 1 and %q", reaped, sent, want)
			}
			if got := state(t, st, "m1", "package"); got != "in_progress 0 error=- last=- retry=false sent=false" {
				t.Errorf("the silent step: %s", got)
			}
			back()
			reaped, sent = sweep(t, s, b)
			want := []string{events.TopicAnalyzed + " m1 transcode retry retry movie", events.TopicEnriched + " e1 analyze retry retry episode"}
			if reaped != 0 || !slices.Equal(sent, want) { // its worker is given time
				t.Errorf("with the storage back %d were reaped and %q sent, want %q", reaped, sent, want)
			}
		})
	}
}

// A title that gets no package is not taken in while its storage is away.
func TestL_C23_NoTitleIsTakenInOnAnAwayStorage(t *testing.T) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			st, s, b, two := stored(t)
			refused := `failures = 1, error = '` + refusal + `', lasterror = '` + refusal + `', nextretryat = now() + interval '1 minute'`
			put(t, st, "m1", "transcode", "failed", refused)
			put(t, st, "m2", "transcode", "failed", refused)
			back := way.Take(t, two, two.Fast)
			if n, err := s.TakeIn(context.Background(), nil); err != nil || n != 1 {
				t.Errorf("TakeIn: %d, %v", n, err)
			}
			if got, want := b.take(), []string{events.TopicTranscoded + " m2 takein takein takein movie"}; !slices.Equal(got, want) {
				t.Errorf("sent %q, want %q", got, want)
			}
			back()
			if n, err := s.TakeIn(context.Background(), nil); err != nil || n != 1 {
				t.Errorf("TakeIn with the storage back: %d, %v", n, err)
			}
		})
	}
}

// An analysis and a take-in that waited for their storage are sent once it is
// back, each saying what it said before; one that waits since a moment ago is
// its worker's to ask for.
func TestL_C23_WhatWaitedForItsStorageIsSent(t *testing.T) {
	st, s, b, two := stored(t)
	waits := func(what, ago string) string {
		return `dispatchedat = NULL, attempts = 0, details = '` + waitsAway + what + `', modifiedat = localtimestamp - interval '` + ago + `'`
	}
	put(t, st, "m1", "chapter", "pending", waits("; new file", "11 minutes"))
	put(t, st, "m1", "silence", "pending", waits("", "1 minute"))
	put(t, st, "e1", "takein", "pending", waits("; the transcode was refused", "11 minutes"))
	back := two.Stall(two.Fast)
	if _, sent := sweep(t, s, b); len(sent) != 0 {
		t.Errorf("sent while the storage is away: %q", sent)
	}
	back()
	_, sent := sweep(t, s, b)
	if len(sent) != 2 || !slices.ContainsFunc(sent, func(m string) bool { return m == events.TopicTranscoded+" e1 takein takein takein episode" }) {
		t.Errorf("sent %q, want the take-in and the analysis", sent)
	}
	for _, c := range [][3]string{{"m1", "chapter", "new file true"}, {"e1", "takein", "the transcode was refused true"},
		{"m1", "silence", waitsAway + " false"}} {
		var is string
		if err := st.Pool().QueryRow(context.Background(), `SELECT concat_ws(' ', details, (dispatchedat IS NOT NULL)::text)
			FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = $2`, c[0], c[1]).Scan(&is); err != nil || is != c[2] {
			t.Errorf("%s of %s: %q, %v; want %q", c[1], c[0], is, err, c[2])
		}
	}
}
