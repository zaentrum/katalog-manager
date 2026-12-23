package library

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A change of the source that is written and not committed when its title is to
// follow it is waited for, and counts: the title stays where that left it.
func TestATitleDoesNotFollowAnOriginalSomeoneElseChanges(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct{ meanwhile, want string }{
		"claimed to be retired": {`UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE item_id = 'film'`,
			"retiring OLD, asset OLD"},
		"given a third place": {`UPDATE com_nalet_katalog_itemsources SET arrivalpath = '/third' WHERE item_id = 'film';
			UPDATE com_nalet_katalog_playbackassets SET path = '/third' WHERE item_id = 'film'`, "present /third, asset /third"},
		"removed with its title": {`DELETE FROM com_nalet_katalog_itemsources WHERE item_id = 'film';
			DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = 'film'`, ", asset "},
		"superseded by another file": {`UPDATE com_nalet_katalog_itemsources SET state = 'superseded' WHERE item_id = 'film';
			UPDATE com_nalet_katalog_playbackassets SET path = '/replacement', sourceid = NULL WHERE item_id = 'film'`,
			"superseded OLD, asset /replacement"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLooking(t)
			st := l.st
			p := PathsOf(l.cfg)
			storetest.AddItem(t, st, "film", "movie", "Film", "")
			old, path := l.dir+"/m/old.mkv", l.file("m/new.mkv")
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a', 'film', $1, true)`, old)
			k, err := p.AddSource(ctx, st.Pool(), "film", old, 4, "sha256:"+SHA256([]byte("film")))
			if err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = $1 WHERE id = 'a'`, k.ID)
			was, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			tx, err := st.Pool().Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			var pid int
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(ctx, c.meanwhile); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- p.Follow(ctx, st.Pool(), k, path, was) }()
			for end := time.Now().Add(30 * time.Second); storetest.Count(t, st, `SELECT count(*) FROM pg_stat_activity
				WHERE wait_event_type = 'Lock' AND $1 = ANY(pg_blocking_pids(pid))`, pid) == 0; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("it never waits")
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, ErrFollowed) {
				t.Errorf("it answers %v, want that something changed", err)
			}
			var got string
			if err := st.Pool().QueryRow(ctx, `SELECT COALESCE((SELECT state || ' ' || arrivalpath FROM com_nalet_katalog_itemsources WHERE item_id = 'film'), '')
				|| ', asset ' || COALESCE((SELECT path FROM com_nalet_katalog_playbackassets WHERE item_id = 'film'), '')`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got = strings.NewReplacer(path, "NEW", old, "OLD").Replace(got); got != c.want {
				t.Errorf("it is %q, want %q", got, c.want)
			}
		})
	}
}

// A title follows its original to its new place, its asset and its source
// together, only from where the original was known to be, and to a place no other
// title has.
func TestATitleFollowsItsOriginalFromWhereItWas(t *testing.T) {
	ctx := context.Background()
	const asset, source = `UPDATE com_nalet_katalog_playbackassets SET path = `, `UPDATE com_nalet_katalog_itemsources SET arrivalpath = `
	for name, c := range map[string]struct {
		meanwhile string // written after the original was found at NEW, its new place
		follows   bool
		changed   bool   // whether the answer is ErrFollowed
		at        string // where the asset and the source are after it
	}{
		"nothing happened": {follows: true, at: "NEW"},
		"it followed already": {meanwhile: asset + `'NEW' WHERE item_id = 'film'; ` + source + `'NEW' WHERE item_id = 'film'`,
			follows: true, at: "NEW"},
		"it followed to a third place": {meanwhile: asset + `'/third' WHERE item_id = 'film'; ` + source + `'/third' WHERE item_id = 'film'`,
			changed: true, at: "/third"},
		"it is being retired": {meanwhile: `UPDATE com_nalet_katalog_itemsources SET state = 'retiring' WHERE item_id = 'film'`,
			changed: true, at: "OLD"},
		"the new place is another title's": {meanwhile: `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary)
			VALUES ('taken', 'other', 'NEW', true)`, changed: true, at: "OLD"},
		"its source cannot be written": {meanwhile: `ALTER TABLE com_nalet_katalog_itemsources ADD CONSTRAINT stays CHECK (arrivalpath <> 'NEW')`,
			at: "OLD"},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLooking(t)
			st := l.st
			p := PathsOf(l.cfg)
			storetest.AddItem(t, st, "film", "movie", "Film", "")
			old, path := l.dir+"/m/old.mkv", l.file("m/new.mkv")
			places := strings.NewReplacer("NEW", path, "OLD", old)
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a', 'film', $1, true)`, old)
			k, err := p.AddSource(ctx, st.Pool(), "film", old, 4, "sha256:"+SHA256([]byte("film")))
			if err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET sourceid = $1 WHERE id = 'a'`, k.ID)
			was, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if c.meanwhile != "" {
				storetest.Exec(t, st, places.Replace(c.meanwhile))
			}
			err = p.Follow(ctx, st.Pool(), k, path, was)
			if (err == nil) != c.follows || errors.Is(err, ErrFollowed) != c.changed {
				t.Errorf("it answers %v; want that it follows: %v, that something changed: %v", err, c.follows, c.changed)
			}
			at := places.Replace(c.at)
			if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_playbackassets p, com_nalet_katalog_itemsources s
				WHERE p.item_id = 'film' AND s.item_id = 'film' AND p.path = $1 AND s.arrivalpath = $1`, at); n != 1 {
				t.Errorf("the asset and the source are not both at %s", at)
			}
		})
	}
}
