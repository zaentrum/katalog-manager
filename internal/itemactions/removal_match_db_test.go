package itemactions

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C50: a removal that says which match its caller saw, and that the file
// is not what it was matched to.

const wrongFilm = "f1f1f1f1-0000-4000-8000-000000000021"

// newMatched is the catalog of newRemoving with its series matched to 700, and a
// movie matched to 900, on a server that has a bus.
func newMatched(t *testing.T, layout string) *removing {
	t.Helper()
	r := newRemoving(t, layout)
	factstest.On(t, r.st)
	r.film(t)
	r.match(t, series, "700")
	factstest.Send(t, r.st)
	return r
}

// film adds the movie, matched, with its file.
func (r *removing) film(t *testing.T) {
	t.Helper()
	if r.layout == "v2" {
		r.original[wrongFilm], r.pkg[wrongFilm] = r.title(t, wrongFilm, "movie", "", true)
	} else {
		storetest.AddItem(t, r.st, wrongFilm, "movie", "Title f1f1", "")
		r.pkg[wrongFilm] = packageRoot(r.cfg.PackagesRoot, "movie", wrongFilm)
		manifest := filepath.Join(r.pkg[wrongFilm], "manifest.json")
		librarytest.Write(t, manifest, []byte("{}"))
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
			VALUES ('k-wrong', $1, $2, false, 'packaged')`, wrongFilm, manifest)
		r.original[wrongFilm] = filepath.Join(r.cfg.NFSRoot, "A Film", wrongFilm+".mkv")
		librarytest.Write(t, r.original[wrongFilm], []byte("an original"))
		file(t, r.st, wrongFilm, r.original[wrongFilm])
	}
	r.match(t, wrongFilm, "900")
}

// match matches the title to the id.
func (r *removing) match(t *testing.T, id, tmdb string) {
	t.Helper()
	storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES (gen_random_uuid()::varchar, $1, 'tmdb', $2)`, id, tmdb)
}

// matchAgain matches the title to another id.
func (r *removing) matchAgain(t *testing.T, id string) {
	t.Helper()
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemexternalids SET externalid = externalid || '1' WHERE item_id = $1`, id)
}

func (r *removing) wrongs(t *testing.T) []factstest.Fact {
	t.Helper()
	return factstest.Of(factstest.FileWrong, factstest.Send(t, r.st))
}

// asked is what one says who saw seen of the match.
func asked(seen string, wrong bool) store.MatchAsk {
	return store.MatchAsk{Seen: &seen, FileWrong: wrong}
}

// asks is what one says who sees the item now.
func (r *removing) asks(t *testing.T, id string, wrong bool) store.MatchAsk {
	t.Helper()
	return asked(seenNow(t, r.st, id), wrong)
}

func seenNow(t *testing.T, st *store.Store, id string) (seen string) {
	t.Helper()
	if err := st.Pool().QueryRow(context.Background(), `SELECT COALESCE(katalog_match_seen($1), '')`, id).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	return seen
}

func matchCode(err error) string {
	var no *store.MatchRefused
	if errors.As(err, &no) {
		return no.Code
	}
	return fmt.Sprint(err)
}

// K.C50: with fileWrong one fact goes with the title, and says that it stays not;
// without it only what was seen is looked at.
func TestKC50ARemovalSaysThatTheFileIsAnother(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, files := range []bool{false, true} {
			r := newMatched(t, layout)
			res, err := r.svc.RemoveAsked(ctx, wrongFilm, files, files, "", nil, r.asks(t, wrongFilm, true))
			if err != nil || !res.Deleted || r.has(t, wrongFilm) {
				t.Fatalf("RemoveAsked: %+v, %v", res, err)
			}
			got := r.wrongs(t)
			if len(got) != 1 || got[0].ItemID != wrongFilm || got[0].Outcome != "other" || got[0].By != "admin" || got[0].Kept ||
				fmt.Sprint(got[0].Missing) != "map[tmdb:900]" {
				t.Errorf("told %+v", got)
			}
			one := int32(1)
			if res, err := r.svc.RemoveAsked(ctx, rmDirect, files, files, "", &one, r.asks(t, rmDirect, true)); err != nil || !res.Deleted {
				t.Fatalf("an episode: %+v, %v", res, err)
			}
			got = r.wrongs(t)
			if len(got) != 1 || got[0].ItemID != rmDirect || fmt.Sprint(got[0].Missing) != "map[episodeNumber:1 seasonNumber:1 tmdb:700]" {
				t.Errorf("of an episode told %+v", got)
			}
			if res, err := r.svc.RemoveAsked(ctx, series, files, files, "", nil, r.asks(t, series, false)); err != nil || !res.Deleted {
				t.Fatalf("a series: %+v, %v", res, err)
			}
			if got := r.wrongs(t); len(got) != 0 {
				t.Errorf("without fileWrong told %+v", got)
			}
		}
	})
}

// K.C50: each episode that loses its file by the removal is told, with its own
// numbers: those that stay say so.
func TestKC50EachEpisodeThatLosesItsFileIsTold(t *testing.T) {
	r := newMatched(t, "legacy")
	ctx := context.Background()
	storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1`, rmRetired)
	if _, err := library.Link(ctx, r.st.Pool(), rmDirect, rmRetired); err != nil {
		t.Fatal(err)
	}
	if _, err := r.svc.RemoveAsked(ctx, rmDirect, true, true, "", nil, r.asks(t, rmDirect, true)); err != nil {
		t.Fatal(err)
	}
	said := map[string]string{}
	for _, f := range r.wrongs(t) {
		said[f.ItemID] = fmt.Sprintf("%v %v %v %v", f.Kept, f.Missing["seasonNumber"], f.Missing["episodeNumber"], f.Missing["tmdb"])
	}
	if want := (map[string]string{rmDirect: "false 1 1 700", rmRetired: "true 1 2 700"}); fmt.Sprint(said) != fmt.Sprint(want) {
		t.Errorf("told %v, want %v", said, want)
	}
}

// K.C50: each refusal of deleteItem by its name: neither a row nor a file goes,
// and nothing is told.
func TestKC50WhatARemovalRefuses(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newMatched(t, layout)
		r.match(t, rmOther, "701")
		storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET episodenumber = NULL WHERE id = $1`, rmElsewhere)
		bare := "f1f1f1f1-0000-4000-8000-000000000022"
		storetest.AddItem(t, r.st, bare, "movie", "Never Matched", "")
		fileless := "f1f1f1f1-0000-4000-8000-000000000023"
		storetest.AddItem(t, r.st, fileless, "movie", "Without A File", "")
		r.match(t, fileless, "902")
		factstest.Send(t, r.st)
		for _, c := range []struct {
			what, id string
			ask      store.MatchAsk
			code     string
		}{
			{"another was seen", wrongFilm, asked("", false), "MATCH_CHANGED"},
			{"another was seen, the file wrong", wrongFilm, r.asks(t, bare, true), "MATCH_CHANGED"},
			{"its series was seen", rmDirect, r.asks(t, series, true), "MATCH_CHANGED"},
			{"an episode of the series was seen", series, r.asks(t, rmDirect, false), "MATCH_CHANGED"},
			{"the season's series was seen", rmSeason, r.asks(t, series, false), "MATCH_CHANGED"},
			{"what was seen is not said", wrongFilm, store.MatchAsk{FileWrong: true}, "SEEN_NEEDED"},
			{"a series' file", series, r.asks(t, series, true), "NOT_FOR_SERIES"},
			{"a season's file", rmSeason, r.asks(t, rmSeason, true), "NOT_FOR_SERIES"},
			{"a title without a match", bare, store.MatchAsk{FileWrong: true}, "NOT_MATCHED"},
			{"an episode without its numbers", rmElsewhere, r.asks(t, rmElsewhere, true), "NOT_MATCHED"},
			{"a title without a file", fileless, r.asks(t, fileless, true), "NO_FILE"},
		} {
			_, err := r.svc.RemoveAsked(ctx, c.id, true, true, "", nil, c.ask)
			if got := matchCode(err); got != c.code {
				t.Errorf("%s: %s, want %s", c.what, got, c.code)
			}
			r.untouched(t, c.what, append(rmAll(), wrongFilm, bare, fileless, rmElsewhere)...)
			if got := r.wrongs(t); len(got) != 0 {
				t.Errorf("%s: told %+v", c.what, got)
			}
		}
		if len(r.bus.ids) != 0 {
			t.Errorf("a removal is announced: %q", r.bus.ids)
		}
	})
}

// K.C50: a match made once the removal has begun refuses it, too, before a row or
// a file goes: of a title, and of a series by its first episode.
func TestKC50AMatchMadeAsTheTitleGoesRefusesTheRemoval(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, c := range []struct {
			id, first, matched string
			wrong              bool
		}{{wrongFilm, wrongFilm, wrongFilm, true}, {rmDirect, rmDirect, series, true}, {series, "", series, false}} {
			r := newMatched(t, layout)
			ask, changed := r.asks(t, c.id, c.wrong), false
			r.re.before = func(of string) {
				if !changed {
					changed = true
					r.matchAgain(t, c.matched)
				}
			}
			_, err := r.svc.RemoveAsked(ctx, c.id, true, true, "", nil, ask)
			if got := matchCode(err); !changed || got != "MATCH_CHANGED" {
				t.Errorf("%s: %s, changed %v", c.id, got, changed)
			}
			r.untouched(t, c.id, append(rmAll(), wrongFilm)...)
			if got := r.wrongs(t); len(got) != 0 {
				t.Errorf("%s: told %+v", c.id, got)
			}
		}
	})
}

// killed fails every statement from the one numbered at on.
type killed struct {
	mu    sync.Mutex
	n, at int
}

func (k *killed) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.n++; k.at == 0 || k.n < k.at {
		return ctx
	}
	dead, stop := context.WithCancel(ctx)
	stop()
	return dead
}

func (*killed) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (k *killed) set(at int) (made int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	made, k.n, k.at = k.n, 0, at
	return made
}

// K.C50: a removal killed at any statement, or as a folder of it has left its
// place, tells the fact where the title is gone and nothing where it is there;
// asked for again it is told once in all.
func TestKC50ARemovalKilledAnywhereIsToldOnce(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newMatched(t, layout)
		k := &killed{}
		st, err := store.New(ctx, r.st.Pool().Config().ConnString(), "", "", func(c *pgxpool.Config) { c.ConnConfig.Tracer = k })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		svc := New(st, r.cfg, processing.New(st.Pool()), nil).WithReencoder(r.re)
		svc.events = r.bus
		remove := func() error {
			_, err := svc.RemoveAsked(ctx, wrongFilm, true, true, "", nil, r.asks(t, wrongFilm, true))
			return err
		}
		if err := remove(); err != nil {
			t.Fatal(err)
		}
		r.film(t)
		r.wrongs(t)
		k.set(0)
		if err := remove(); err != nil {
			t.Fatal(err)
		}
		statements := k.set(0)
		r.wrongs(t)
		step := 1
		if testing.Short() {
			step = 5
		}
		gone, stayed := 0, 0
		after := func(when string) {
			t.Helper()
			told := len(r.wrongs(t))
			if r.has(t, wrongFilm) {
				if stayed++; told != 0 {
					t.Fatalf("%s: the title is there, and it is told", when)
				}
				if _, err := r.svc.RemoveAsked(ctx, wrongFilm, true, true, "", nil, r.asks(t, wrongFilm, true)); err != nil {
					t.Fatalf("%s, asked again: %v", when, err)
				}
				told = len(r.wrongs(t))
			} else {
				gone++
			}
			if told != 1 {
				t.Fatalf("%s: told %d times in all", when, told)
			}
		}
		for at := 1; at <= statements+1; at += step {
			r.film(t)
			r.wrongs(t)
			k.set(at)
			_ = remove()
			k.set(0)
			after(fmt.Sprintf("killed at statement %d of %d", at, statements))
		}
		if gone == 0 || stayed == 0 {
			t.Errorf("killed before and after it went: %d and %d times", stayed, gone)
		}
		was := movedAside
		defer func() { movedAside = was }()
		r.film(t)
		r.wrongs(t)
		func() {
			defer func() {
				if p := recover(); p != "killed" {
					t.Fatalf("no folder left its place: %v", p)
				}
				movedAside = was
			}()
			movedAside = func(string) { panic("killed") }
			_ = remove()
		}()
		after("killed at a folder")
	})
}

// K.C50: a fact that can't be written keeps the title and its files.
func TestKC50NoRemovalWithoutItsFact(t *testing.T) {
	r := newMatched(t, "v2")
	storetest.Exec(t, r.st, `CREATE FUNCTION no_wrong() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
		IF NEW.topic = 'catalog.file.wrong' THEN RAISE EXCEPTION 'no fact today'; END IF; RETURN NEW; END $$`)
	storetest.Exec(t, r.st, `CREATE TRIGGER no_wrong BEFORE INSERT ON com_nalet_katalog_facts FOR EACH ROW EXECUTE FUNCTION no_wrong()`)
	if _, err := r.svc.RemoveAsked(context.Background(), wrongFilm, true, true, "", nil, r.asks(t, wrongFilm, true)); err == nil {
		t.Error("it says that it is done")
	}
	r.untouched(t, "no fact", wrongFilm)
}

// K.C50: a removal given up as a deadlock is taken again, and is told once.
func TestKC50ARemovalGivenUpIsToldOnce(t *testing.T) {
	for _, late := range []bool{false, true} {
		r := newMatched(t, "legacy")
		r.deadlocksAt(t, wrongFilm, 2, late)
		if _, err := r.svc.RemoveAsked(context.Background(), wrongFilm, false, false, "", nil, r.asks(t, wrongFilm, true)); err != nil {
			t.Fatal(err)
		}
		if got := r.wrongs(t); len(got) != 1 {
			t.Errorf("late %v: told %+v", late, got)
		}
	}
}

// K.C50: the holder of a file and an episode it covers go at once, each as a wrong
// file or the covered one without a word: the holder is told once, and the covered
// one never twice.
func TestKC50AHolderAndTheEpisodeItCoversAreEachToldOnce(t *testing.T) {
	ctx := context.Background()
	r := newMatched(t, "legacy")
	ends := map[string]int{}
	for n := range 20 {
		holder, covered := fmt.Sprintf("a1%06d-0000-4000-8000-000000000001", n), fmt.Sprintf("a2%06d-0000-4000-8000-000000000002", n)
		if n%2 == 1 {
			holder, covered = covered, holder
		}
		r.episode(t, holder, series, false)
		storetest.AddItem(t, r.st, covered, "episode", "Covered", series)
		for i, id := range []string{holder, covered} {
			storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_items SET seasonnumber = 7, episodenumber = $2 WHERE id = $1`, id, 2*n+i+1)
		}
		if _, err := library.Link(ctx, r.st.Pool(), holder, covered); err != nil {
			t.Fatal(err)
		}
		r.wrongs(t)
		ofHolder, ofCovered := r.asks(t, holder, true), r.asks(t, covered, true)
		if n%4 >= 2 {
			ofCovered = store.MatchAsk{}
		}
		errs := make(chan string, 2)
		ahead := time.Duration(rand.IntN(6000)-3000) * time.Microsecond
		go func() {
			time.Sleep(max(0, ahead))
			_, err := r.svc.RemoveAsked(ctx, holder, true, true, "", nil, ofHolder)
			errs <- "holder " + matchCode(err)
		}()
		go func() {
			time.Sleep(max(0, -ahead))
			_, err := r.svc.RemoveAsked(ctx, covered, false, false, "", nil, ofCovered)
			errs <- "covered " + matchCode(err)
		}()
		for range 2 {
			select {
			case e := <-errs:
				ends[e]++
				if e != "holder <nil>" && e != "covered <nil>" && e != "covered MATCH_CHANGED" {
					t.Fatalf("round %d: %s", n, e)
				}
			case <-time.After(60 * time.Second):
				t.Fatalf("round %d: one waits for the other for good", n)
			}
		}
		said := map[string]int{}
		for _, f := range r.wrongs(t) {
			said[f.ItemID]++
		}
		if r.has(t, holder) || said[holder] != 1 || said[covered] > 1 {
			t.Errorf("round %d: the holder is there: %v, and they are told %v", n, r.has(t, holder), said)
		}
		// Refused, the covered one has no file any more that could be wrong.
		if r.has(t, covered) {
			if _, err := r.svc.RemoveAsked(ctx, covered, false, false, "", nil, r.asks(t, covered, true)); matchCode(err) != "NO_FILE" {
				t.Errorf("round %d: without its file it is refused with %v", n, err)
			}
			storetest.Exec(t, r.st, `DELETE FROM com_nalet_katalog_items WHERE id = $1`, covered)
		}
	}
	t.Logf("%v", ends)
}

// K.C50: what was seen before replaceSource gave the title another file neither
// answers for the new one nor deletes it.
func TestKC50AReplacedFileIsNotTheOneSeen(t *testing.T) {
	ctx := context.Background()
	f := newReplacing(t)
	f.write(t, "packages/movies/"+bunny[:2]+"/"+bunny+"/manifest.json", 10)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, bunny)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('bunny-tmdb', $1, 'tmdb', '900')`, bunny)
	seen := seenNow(t, f.st, bunny)
	if res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if err := f.st.AnswerMatch(ctx, bunny, seen, store.AnswerPart); matchCode(err) != "MATCH_CHANGED" {
		t.Errorf("an answer: %v", err)
	}
	for _, wrong := range []bool{true, false} {
		if _, err := f.svc.RemoveAsked(ctx, bunny, true, true, "", nil, asked(seen, wrong)); matchCode(err) != "MATCH_CHANGED" || !there(f.cur) {
			t.Errorf("a removal, fileWrong %v: %v, the new file is there: %v", wrong, err, there(f.cur))
		}
	}
	if _, err := f.svc.RemoveAsked(ctx, bunny, true, true, "", nil, asked(seenNow(t, f.st, bunny), true)); err != nil || there(f.cur) {
		t.Errorf("of the file seen: %v, it is there: %v", err, there(f.cur))
	}
}

// K.C50: the answer to a title's match says nothing any more once replaceSource
// gave the title another file.
func TestKC50AReplacedFileEndsTheAnswer(t *testing.T) {
	ctx := context.Background()
	f := newReplacing(t)
	storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, bunny)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid) VALUES ('bunny-tmdb', $1, 'tmdb', '900')`, bunny)
	read := func() (*store.MatchCheck, string) {
		t.Helper()
		of, err := f.st.MatchChecksOf(ctx, []string{bunny})
		if err != nil || of[bunny] == nil {
			t.Fatalf("no match: %v", err)
		}
		if of[bunny].Answer == nil {
			return of[bunny], ""
		}
		return of[bunny], of[bunny].Answer.Answer
	}
	match, _ := read()
	if err := f.st.AnswerMatch(ctx, bunny, match.Seen, store.AnswerPart); err != nil {
		t.Fatal(err)
	}
	if _, answer := read(); answer != "PART" {
		t.Fatalf("the answer is %q", answer)
	}
	if res, err := f.svc.ReplaceSource(asOperator, graph.ReplaceSourceRequest{ItemID: bunny, Path: f.cur}); err != nil || !res.Replaced {
		t.Fatalf("ReplaceSource: %+v, %v", res, err)
	}
	if now, answer := read(); answer != "" || now.Revision != match.Revision {
		t.Errorf("with another file the answer is %q, the revision %d", answer, now.Revision)
	}
}

// No sentence a removal is refused with names a title, a file or a path.
func TestKC50ARefusalNamesNoTitle(t *testing.T) {
	r := newMatched(t, "v2")
	for _, ask := range []store.MatchAsk{asked("", true), {FileWrong: true}} {
		_, err := r.svc.RemoveAsked(context.Background(), wrongFilm, true, true, "", nil, ask)
		if err == nil || strings.Contains(err.Error(), "/") ||
			slices.ContainsFunc(titlesOf(t, r.st), func(title string) bool { return strings.Contains(err.Error(), title) }) {
			t.Errorf("it says %v", err)
		}
	}
}

func titlesOf(t *testing.T, st *store.Store) []string {
	t.Helper()
	rows, err := st.Pool().Query(context.Background(), `SELECT title FROM com_nalet_katalog_items`)
	if err != nil {
		t.Fatal(err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return all
}
