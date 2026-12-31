package tmdb

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/itemactions"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C50: who acts on what they saw of a match changes nothing once any of
// it is another.

// folders makes the folders a removal looks into.
func (w *wholeWorld) folders(t *testing.T) {
	t.Helper()
	for _, dir := range []string{w.cfg.PackagesRoot, w.cfg.NFSRoot, w.cfg.ExtrasRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// onDisk gives the title's file a place on disk, and answers it.
func (w *wholeWorld) onDisk(t *testing.T, id string) string {
	t.Helper()
	path := filepath.Join(w.cfg.NFSRoot, id, "a.mkv")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("film "+id), 0o644); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET path = $2 WHERE item_id = $1`, id, path)
	return path
}

// K.C50: after another match, an answer, a description by hand or another file none
// of the calls writes anything: neither a row nor a file goes and nothing is told.
func TestKC50WhatChangedSinceRefusesEachCall(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	w.folders(t)
	actions := itemactions.New(w.st, w.cfg, processing.New(w.st.Pool()), nil)
	remove := func(files, wrong bool) func(id, seen string) error {
		return func(id, seen string) error {
			_, err := actions.RemoveAsked(ctx, id, files, files, "", nil, ask(seen, wrong))
			return err
		}
	}
	answer := func(a string) func(id, seen string) error {
		return func(id, seen string) error { return w.st.AnswerMatch(ctx, id, seen, a) }
	}
	describe := func(on bool) func(id, seen string) error {
		return func(id, seen string) error { return w.s.DescribeByHand(ctx, id, on, &seen) }
	}
	since := map[string]func(t *testing.T, id string){
		"matched again":            func(t *testing.T, id string) { w.identify(t, id, newFilm) },
		"the same match, again":    func(t *testing.T, id string) { w.identify(t, id, oldFilm) },
		"answered":                 func(t *testing.T, id string) { must(t, answer(store.AnswerRight)(id, w.seen(t, id))) },
		"answered as a part":       func(t *testing.T, id string) { must(t, answer(store.AnswerPart)(id, w.seen(t, id))) },
		"described by hand":        func(t *testing.T, id string) { w.describe(t, id, true) },
		"replaced":                 func(t *testing.T, id string) { w.source(t, id) },
		"written over":             func(t *testing.T, id string) { w.file(t, id, `sizebytes = 77`) },
		"written over, as long":    func(t *testing.T, id string) { w.file(t, id, `filemodifiedat = '2026-05-05'`) },
		"another row of its file":  func(t *testing.T, id string) { w.file(t, id, `id = gen_random_uuid()::varchar`) },
		"packaged, no original":    func(t *testing.T, id string) { w.file(t, id, `kind = 'packaged', isprimary = false`) },
		"a file more, no original": func(t *testing.T, id string) { w.file(t, id, `kind = 'original', isprimary = false`) },
	}
	calls := map[string]func(id, seen string) error{
		"RIGHT":                        answer(store.AnswerRight),
		"PART":                         answer(store.AnswerPart),
		"identify":                     func(id, seen string) error { return w.saying(id, newFilm, ask(seen, false)) },
		"identify with fileWrong":      func(id, seen string) error { return w.saying(id, newFilm, ask(seen, true)) },
		"describeByHand":               describe(true),
		"describeByHand off":           describe(false),
		"deleteItem":                   remove(false, false),
		"deleteItem, its files":        remove(true, false),
		"deleteItem with fileWrong":    remove(true, true),
		"deleteItem, wrong, file kept": remove(false, true),
	}
	since["its file gone"] = func(t *testing.T, id string) {
		storetest.Exec(t, w.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, id)
	}
	for what, change := range since {
		id := w.title(t)
		path := w.onDisk(t, id)
		w.file(t, id, `sizebytes = 1000, filemodifiedat = '2026-04-04'`)
		seen := w.seen(t, id)
		change(t, id)
		w.told(t, id)
		was := w.now(t, id)
		for call, do := range calls {
			if got := codeOf(do(id, seen)); got != "MATCH_CHANGED" {
				t.Errorf("%s, then %s: %q", what, call, got)
			}
			if now := w.now(t, id); now != was {
				t.Fatalf("%s, then %s: it is\n%s\nwas\n%s", what, call, now, was)
			}
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("%s, then %s: %v", what, call, err)
			}
			if got := w.told(t, id); got != "" {
				t.Errorf("%s, then %s: told %s", what, call, got)
			}
		}
	}
	// With what is so, each of them does it.
	for call, do := range calls {
		id := w.title(t)
		w.onDisk(t, id)
		if err := do(id, w.seen(t, id)); err != nil {
			t.Errorf("%s of what was seen: %v", call, err)
		}
	}
}

// file changes the row of the title's file.
func (w *wholeWorld) file(t *testing.T, id, set string) {
	t.Helper()
	storetest.Exec(t, w.st, `UPDATE com_nalet_katalog_playbackassets SET `+set+` WHERE item_id = $1`, id)
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// K.C50: the match is held as it is compared: whoever is about to change it is
// waited for, and seen.
func TestKC50AMatchThatIsBeingChangedIsWaitedFor(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	dead := &gaveUp{}
	mine := w.on(t, w.beside(t, dead))
	for what, do := range map[string]func(id, seen string) error{
		"identify":       func(id, seen string) error { return mine.saying(id, newFilm, ask(seen, true)) },
		"answerMatch":    func(id, seen string) error { return mine.st.AnswerMatch(ctx, id, seen, store.AnswerPart) },
		"describeByHand": func(id, seen string) error { return mine.s.DescribeByHand(ctx, id, true, &seen) },
	} {
		t.Run(what, func(t *testing.T) {
			id := w.title(t)
			seen := w.seen(t, id)
			w.told(t, id)
			tx, err := w.st.Pool().Begin(ctx)
			must(t, err)
			defer func() { _ = tx.Rollback(ctx) }()
			// What the trigger does as a new match is committed, whoever writes it: a
			// writer that does not hold the title's row, too.
			_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_matches SET revision = revision + 1 WHERE item_id = $1`, id)
			must(t, err)
			holder := tx.Conn().PgConn().PID()
			done := make(chan error, 1)
			go func() { done <- do(id, seen) }()
			for storetest.Count(t, w.st, `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND $1::int = ANY (pg_blocking_pids(pid))`, holder) == 0 {
				select {
				case err := <-done:
					t.Fatalf("it waits for nobody: %v", err)
				case <-time.After(5 * time.Millisecond):
				}
			}
			must(t, tx.Commit(ctx))
			if got := codeOf(<-done); got != "MATCH_CHANGED" {
				t.Errorf("it ends with %q", got)
			}
			// Seen as it is held, and not because the database gave it up as it wrote.
			if gave := dead.take(); len(gave) != 0 {
				t.Errorf("it was given up: %s", gave[0])
			}
			if got := fmt.Sprint(w.revision(t, id), w.told(t, id)); got != "2" {
				t.Errorf("its match is, and it is told, %s", got)
			}
		})
	}
}

// K.C50: of a title with several files none is named, as nobody knows which one is
// wrong.
func TestKC50OfSeveralFilesNoneIsNamed(t *testing.T) {
	ctx := context.Background()
	w := newWholeWorld(t)
	w.folders(t)
	actions := itemactions.New(w.st, w.cfg, processing.New(w.st.Pool()), nil)
	for what, do := range map[string]func(id string) error{
		"answerMatch": func(id string) error { return w.st.AnswerMatch(ctx, id, w.seen(t, id), store.AnswerPart) },
		"identify":    func(id string) error { return w.saying(id, newFilm, w.asks(t, id, true)) },
		"deleteItem": func(id string) error {
			_, err := actions.RemoveAsked(ctx, id, false, false, "", nil, w.asks(t, id, true))
			return err
		},
	} {
		for _, several := range []bool{false, true} {
			id := w.title(t)
			source := w.source(t, id)
			if several {
				storetest.Exec(t, w.st, `WITH s AS (INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes, state)
						VALUES (gen_random_uuid()::varchar, $1::varchar, 'b.mkv', '/media/b-' || $1::varchar, 1000, 'present') RETURNING id, arrivalpath)
					INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, sourceid)
						SELECT gen_random_uuid()::varchar, $1::varchar, arrivalpath, true, id FROM s`, id)
				source = "-"
			}
			must(t, do(id))
			if got := columnOf(t, w.st, `SELECT COALESCE(data->>'sourceId', '-') FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic = 'catalog.file.wrong'`, id); got != source {
				t.Errorf("%s, several %v: the file is named %s, want %s", what, several, got, source)
			}
		}
	}
}

// K.C50: an episode that goes with its file as the wrong one, beside a new match of
// its series: the file is gone exactly where the removal landed, which is told.
func TestKC50AnEpisodeWithItsFileBesideItsSeries(t *testing.T) {
	ctx := context.Background()
	base := newShows(t)
	base.folders(t)
	dead := &gaveUp{}
	w, other := base.on(t, base.beside(t, dead)), base.on(t, base.beside(t, dead))
	actions := itemactions.New(w.st, w.cfg, processing.New(w.st.Pool()), nil)
	ends := map[string]int{}
	for n := range times(t, "KATALOG_TEST_ROUNDS", 8) {
		ids := base.series(t)
		id := ids[2+n%2]
		for _, of := range ids[2:] { // each has one, else none is told from another's
			base.onDisk(t, of)
		}
		file := filepath.Join(base.cfg.NFSRoot, id, "a.mkv")
		base.told(t, id)
		seen := base.seen(t, id)
		ahead := time.Duration(rand.IntN(60000)-58000) * time.Microsecond
		said, matched := make(chan error, 1), make(chan error, 1)
		go func() {
			time.Sleep(max(0, -ahead))
			film := int64(newFilm)
			matched <- ended(other.s.IdentifyOne(ctx, ids[0], "", &film))
		}()
		go func() {
			time.Sleep(max(0, ahead))
			_, err := actions.RemoveAsked(ctx, id, true, false, "", nil, ask(seen, true))
			said <- err
		}()
		var err error
		for range 2 {
			select {
			case err = <-said:
			case no := <-matched:
				if no != nil {
					t.Fatalf("round %d: the match is lost: %v", n, no)
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("round %d: one waits for the other for good", n)
			}
		}
		code := codeOf(err)
		if ends[code]++; code != "" && code != "MATCH_CHANGED" {
			t.Fatalf("round %d: %v", n, err)
		}
		_, gone := os.Stat(file)
		told := columnOf(t, base.st, `SELECT data->'missing'->>'tmdb' FROM com_nalet_katalog_facts WHERE itemid = $1 AND topic = 'catalog.file.wrong'`, id)
		if (gone != nil) != (code == "") || (told == "9101") != (code == "") {
			t.Fatalf("round %d: ended with %q, the file gone %v, told %q", n, code, gone != nil, told)
		}
		base.gone(t, ids)
	}
	t.Logf("%v, deadlocks tried again: %.300q", ends, dead.take())
}
