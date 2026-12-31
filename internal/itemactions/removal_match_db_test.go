package itemactions

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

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

func asked(revision int32, wrong bool) store.MatchAsk {
	return store.MatchAsk{Revision: &revision, FileWrong: wrong}
}

func matchCode(err error) string {
	var no *store.MatchRefused
	if errors.As(err, &no) {
		return no.Code
	}
	return fmt.Sprint(err)
}

// K.C50: with fileWrong one fact goes with the title, and says that it stays not;
// without it the revision alone is looked at.
func TestKC50ARemovalSaysThatTheFileIsAnother(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, files := range []bool{false, true} {
			r := newMatched(t, layout)
			res, err := r.svc.RemoveAsked(ctx, wrongFilm, files, files, "", nil, asked(1, true))
			if err != nil || !res.Deleted || r.has(t, wrongFilm) {
				t.Fatalf("RemoveAsked: %+v, %v", res, err)
			}
			got := r.wrongs(t)
			if len(got) != 1 || got[0].ItemID != wrongFilm || got[0].Outcome != "other" || got[0].By != "admin" || got[0].Kept ||
				fmt.Sprint(got[0].Missing) != "map[tmdb:900]" {
				t.Errorf("told %+v", got)
			}
			one := int32(1)
			if res, err := r.svc.RemoveAsked(ctx, rmDirect, files, files, "", &one, asked(1, true)); err != nil || !res.Deleted {
				t.Fatalf("an episode: %+v, %v", res, err)
			}
			got = r.wrongs(t)
			if len(got) != 1 || got[0].ItemID != rmDirect || fmt.Sprint(got[0].Missing) != "map[episodeNumber:1 seasonNumber:1 tmdb:700]" {
				t.Errorf("of an episode told %+v", got)
			}
			if res, err := r.svc.RemoveAsked(ctx, series, files, files, "", nil, asked(1, false)); err != nil || !res.Deleted {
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
	if _, err := r.svc.RemoveAsked(ctx, rmDirect, true, true, "", nil, asked(1, true)); err != nil {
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
		factstest.Send(t, r.st)
		for _, c := range []struct {
			what, id string
			ask      store.MatchAsk
			code     string
		}{
			{"another revision", wrongFilm, asked(2, false), "MATCH_CHANGED"},
			{"another revision, the file wrong", wrongFilm, asked(2, true), "MATCH_CHANGED"},
			{"another revision of its series", rmDirect, asked(3, true), "MATCH_CHANGED"},
			{"another revision of a series", series, asked(3, false), "MATCH_CHANGED"},
			{"another revision of a season's series", rmSeason, asked(3, false), "MATCH_CHANGED"},
			{"no revision", wrongFilm, store.MatchAsk{FileWrong: true}, "REVISION_NEEDED"},
			{"a series' file", series, asked(1, true), "NOT_FOR_SERIES"},
			{"a season's file", rmSeason, asked(1, true), "NOT_FOR_SERIES"},
			{"a title without a match", bare, store.MatchAsk{FileWrong: true}, "NOT_MATCHED"},
			{"an episode without its numbers", rmElsewhere, asked(1, true), "NOT_MATCHED"},
		} {
			_, err := r.svc.RemoveAsked(ctx, c.id, true, true, "", nil, c.ask)
			if got := matchCode(err); got != c.code {
				t.Errorf("%s: %s, want %s", c.what, got, c.code)
			}
			r.untouched(t, c.what, append(rmAll(), wrongFilm, bare, rmElsewhere)...)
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
			changed := false
			r.re.before = func(of string) {
				if !changed {
					changed = true
					r.matchAgain(t, c.matched)
				}
			}
			_, err := r.svc.RemoveAsked(ctx, c.id, true, true, "", nil, asked(1, c.wrong))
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
			_, err := svc.RemoveAsked(ctx, wrongFilm, true, true, "", nil, asked(1, true))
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
				if _, err := r.svc.RemoveAsked(ctx, wrongFilm, true, true, "", nil, asked(1, true)); err != nil {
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
	if _, err := r.svc.RemoveAsked(context.Background(), wrongFilm, true, true, "", nil, asked(1, true)); err == nil {
		t.Error("it says that it is done")
	}
	r.untouched(t, "no fact", wrongFilm)
}

// K.C50: a removal given up as a deadlock is taken again, and is told once.
func TestKC50ARemovalGivenUpIsToldOnce(t *testing.T) {
	for _, late := range []bool{false, true} {
		r := newMatched(t, "legacy")
		r.deadlocksAt(t, wrongFilm, 2, late)
		if _, err := r.svc.RemoveAsked(context.Background(), wrongFilm, false, false, "", nil, asked(1, true)); err != nil {
			t.Fatal(err)
		}
		if got := r.wrongs(t); len(got) != 1 {
			t.Errorf("late %v: told %+v", late, got)
		}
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
	if err := f.st.AnswerMatch(ctx, bunny, match.Revision, store.AnswerPart); err != nil {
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
	for _, ask := range []store.MatchAsk{asked(2, true), {FileWrong: true}} {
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
