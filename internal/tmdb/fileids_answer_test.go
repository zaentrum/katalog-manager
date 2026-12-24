package tmdb

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

var configNone config.Config

// Change L.C11 of the specification: what an id of a details file may move, and
// what it may not, once TMDB was asked about it.

const (
	meadowMKV = "films/Happy Meadow (2020)/Happy Meadow (2020).mkv"
	meadowNFO = "films/Happy Meadow (2020)/Happy Meadow (2020).nfo"

	cellarIs = "Dark Cellar|dark cellar|2020|10|18 / Cellars"
	meadowIs = "Happy Meadow|happy meadow|2020|11|0 / Meadows"

	cellarIDs = "imdb tt0000010 file | tmdb 10 file"
)

// twoFilmsFound is filmFound with the other film beside it, matched by its name
// too.
func twoFilmsFound(t *testing.T) (*household, string, string) {
	t.Helper()
	h, cellar := filmFound(t)
	h.put(t, meadowMKV, "other video")
	h.scanAll(t)
	meadow := h.item(t, meadowMKV)
	h.enrich(t, meadow)
	h.db.forget()
	return h, cellar, meadow
}

func TestLC11WhatIsNoIDIsNotTaken(t *testing.T) {
	t.Run("a title without a match is searched by its name", func(t *testing.T) {
		h := newHousehold(t, configNone)
		h.put(t, cellarMKV, "video")
		h.put(t, cellarNFO, nfo(tmdbID("0"), imdbID11("tt0000000"), tvdbID11("none")))
		h.scanAll(t)
		id := h.item(t, cellarMKV)
		h.enrich(t, id)
		if got, want := idsBy(t, h.st, id), "tmdb 10 file"; got != want || h.searched() == 0 {
			t.Errorf("its ids %q, %d searches, want %q", got, h.searched(), want)
		}
	})
	t.Run("leading zeros", func(t *testing.T) {
		h, id := filmFound(t)
		h.put(t, cellarNFO, nfo(tmdbID("010")))
		h.scanAll(t)
		h.noAsk(t)
		if got, want := idsBy(t, h.st, id), "imdb tt0000010 file | tmdb 10 details"; got != want {
			t.Errorf("its ids %q, want %q", got, want)
		}
	})
}

func TestLC11OneIDThatNamesTheMatchKeepsIt(t *testing.T) {
	for name, c := range map[string]struct{ file, found, ids string }{
		"imdb": {imdbID11("tt0000010"), "movie imdb_id tt0000010", "imdb tt0000010 details | tmdb 10 details"},
		"tvdb": {tvdbID11("7010"), "movie tvdb_id 7010", "imdb tt0000010 file | tmdb 10 details | tvdb 7010 details"},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			h.db.found[c.found] = 10
			// The match stays as it is: nothing hangs on it being read again.
			h.db.failing("/3/movie/10", 500)
			h.put(t, cellarNFO, nfo(tmdbID("11"), c.file))
			h.scanAll(t)
			h.enrichAsked(t, 1)
			if got := idsBy(t, h.st, id); got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
			if got := h.is(t, id); got != cellarIs {
				t.Errorf("is %q, want %q", got, cellarIs)
			}
		})
	}
}

func TestLC11TheIMDbIDCountsForMoreThanTheTMDBID(t *testing.T) {
	for name, matched := range map[string]bool{"a new title": false, "a matched title": true} {
		t.Run(name, func(t *testing.T) {
			var h *household
			var id string
			if matched {
				h, id = filmFound(t)
			} else {
				h = newHousehold(t, configNone)
				h.db.details("movie/11", map[string]any{"imdb_id": "tt0000011", "genres": []string{"Meadows"}})
				h.put(t, cellarMKV, "video")
				h.scanAll(t)
				id = h.item(t, cellarMKV)
			}
			h.db.found["movie imdb_id tt0000011"] = 11
			h.put(t, cellarNFO, nfo(tmdbID("12"), imdbID11("tt0000011")))
			h.scanAll(t)
			if matched {
				h.enrichAsked(t, 1)
			} else {
				h.enrich(t, id)
			}
			if got, want := idsBy(t, h.st, id), "imdb tt0000011 details | tmdb 11 details"; got != want {
				t.Errorf("its ids %q, want %q", got, want)
			}
			if got := h.is(t, id); got != meadowIs {
				t.Errorf("is %q, want %q", got, meadowIs)
			}
		})
	}
}

func TestLC11AnIDAnotherTitleHasIsNotTaken(t *testing.T) {
	for name, c := range map[string]struct{ file, said string }{
		"tmdb": {tmdbID("11"), "the TMDB id 11 of "},
		"imdb": {imdbID11("tt0000011"), "the TMDB id 11 of "},
	} {
		t.Run("a matched title, "+name, func(t *testing.T) {
			h, cellar, meadow := twoFilmsFound(t)
			h.db.found["movie imdb_id tt0000011"] = 11
			h.put(t, cellarNFO, nfo(c.file))
			h.scanAll(t)
			h.enrichAsked(t, 1)
			if got := idsBy(t, h.st, cellar); got != cellarIDs {
				t.Errorf("its ids %q, want %q", got, cellarIDs)
			}
			if got := h.is(t, cellar); got != cellarIs {
				t.Errorf("is %q, want %q", got, cellarIs)
			}
			h.says(t, cellar, c.said, "is item "+meadow+"'s", "the match stays")
		})
	}
	t.Run("a new title", func(t *testing.T) {
		h := newHousehold(t, configNone)
		h.put(t, meadowMKV, "other video")
		h.scanAll(t)
		meadow := h.item(t, meadowMKV)
		h.enrich(t, meadow)
		h.db.forget()
		h.put(t, cellarMKV, "video")
		h.put(t, cellarNFO, nfo(tmdbID("11")))
		h.scanAll(t)
		id := h.item(t, cellarMKV)
		h.enrich(t, id)
		if got := idsBy(t, h.st, id); got != "" || h.step(t, id) != "skipped" || h.searched() != 0 {
			t.Errorf("its ids %q, step %q, %d searches", got, h.step(t, id), h.searched())
		}
		h.says(t, id, "the TMDB id 11 of "+filepath.Join(h.root, cellarNFO), "is item "+meadow+"'s", "not given to a second title")
	})
	// An id that only stands beside the one that names the title is left out
	// alone.
	for name, c := range map[string]struct{ file, ids string }{
		"beside the match it has": {tmdbID("10") + tvdbID11("7011"), "imdb tt0000010 file | tmdb 10 details"},
		"beside another":          {tmdbID("12") + tvdbID11("7011"), "imdb tt0000012 file | tmdb 12 details"},
	} {
		t.Run(name, func(t *testing.T) {
			h, cellar, meadow := twoFilmsFound(t)
			h.db.movie(12, "A Third")
			h.db.details("movie/12", map[string]any{"imdb_id": "tt0000012"})
			storetest.Exec(t, h.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
				VALUES (gen_random_uuid()::varchar, $1, 'tvdb', '7011')`, meadow)
			h.put(t, cellarNFO, nfo(c.file))
			h.scanAll(t)
			if c.ids != "imdb tt0000010 file | tmdb 10 details" {
				h.enrichAsked(t, 1)
			} else {
				h.enrich(t, cellar)
			}
			if got := idsBy(t, h.st, cellar); got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
			h.says(t, cellar, "the TheTVDB id 7011 of ", "is item "+meadow+"'s")
		})
	}
}

// A show's id is none of a film's, though the number is the same.
func TestLC11AShowsNumberIsNotAFilms(t *testing.T) {
	h, id := filmFound(t)
	const show = "5e500000-0000-4000-8000-000000000001"
	storetest.AddItem(t, h.st, show, "series", "A Show", "")
	storetest.Exec(t, h.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '11')`, show)
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got := h.is(t, id); got != meadowIs {
		t.Errorf("is %q, want %q", got, meadowIs)
	}
}

// An id a file gave before, which TMDB knows nothing of, confirms no match that
// did not come of the files.
func TestLC11AnUnknownIDConfirmsNoMatch(t *testing.T) {
	h := newHousehold(t, configNone)
	h.db.details("movie/11", map[string]any{"genres": []string{"Meadows"}})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(imdbID11("tt0000404")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	handOver(t, h.st, id, "tmdb", "10")
	h.enrich(t, id)
	h.db.found["movie tvdb_id 7011"] = 11
	h.put(t, cellarNFO, nfo(imdbID11("tt0000404"), tvdbID11("7011")))
	h.scanAll(t)
	h.enrich(t, id)
	if got, want := column(t, h.st, `SELECT concat_ws(' ', externalid, setby) FROM com_nalet_katalog_itemexternalids
		WHERE item_id = $1 AND source = 'tmdb'`, id), "11 details"; got != want {
		t.Errorf("its match %q, want %q", got, want)
	}
}

// A match taking another's place is one look-up of it, also where the old one's
// ids were handed over.
func TestLC11TheNewMatchIsLookedUpOnce(t *testing.T) {
	h := newHousehold(t, configNone)
	h.db.found["movie imdb_id tt0000011"] = 11
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	handOver(t, h.st, id, "tmdb", "10", "tvdb", "7010")
	h.enrich(t, id)
	h.db.forget()
	h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
	h.scanAll(t)
	h.enrich(t, id)
	if got := h.db.calls("/3/movie/11?"); len(got) != 1 {
		t.Errorf("the new match was read %d times: %v", len(got), got)
	}
	if got, want := column(t, h.st, `SELECT rematch::text FROM com_nalet_katalog_items WHERE id = $1`, id), "false"; got != want {
		t.Errorf("still to be matched again: %s", got)
	}
}

// Where the title of the new id is gone when it is read, nothing of the old
// match goes, also of one a file gave.
func TestLC11ANewMatchGoneWhenReadChangesNothing(t *testing.T) {
	h := newHousehold(t, configNone)
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	h.db.found["movie imdb_id tt0000010"] = 10
	h.db.failing("/3/movie/10", 404)
	h.put(t, cellarNFO, nfo(imdbID11("tt0000010")))
	h.scanAll(t)
	h.enrich(t, id)
	if got, want := idsBy(t, h.st, id), "tmdb 11 details"; got != want || h.step(t, id) != "failed" {
		t.Errorf("its ids %q, step %q, want %q failed", got, h.step(t, id), want)
	}
}

// A match that says who made it follows the file, one a hand-over's id found
// too; a person's stays, also by an IMDb id alone, and so does one from before
// the mark, by whichever id it is held.
func TestLC11WhoseMatchItIs(t *testing.T) {
	const moved = "tmdb 11 details"
	for name, c := range map[string]struct {
		make func(t *testing.T, h *household, id string)
		ids  string
	}{
		"found by a hand-over's IMDb id": {func(t *testing.T, h *household, id string) {
			h.db.found["movie imdb_id tt0000010"] = 10
			storetest.Exec(t, h.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1`, id)
			handOver(t, h.st, id, "imdb", "tt0000010")
			h.enrich(t, id)
			if got, want := idsBy(t, h.st, id), "imdb tt0000010 handover | tmdb 10 handover"; got != want {
				t.Fatalf("handed over and found: %q, want %q", got, want)
			}
		}, moved},
		"after words that found nothing": {func(t *testing.T, h *household, id string) {
			if _, _, err := h.s.IdentifyOne(context.Background(), id, "No Such Film", nil); err != nil {
				t.Fatal(err)
			}
		}, moved},
		"an IMDb id of no maker alone": {func(t *testing.T, h *household, id string) {
			storetest.Exec(t, h.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id)
			storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemexternalids SET setby = NULL WHERE item_id = $1`, id)
			// As the mark found it.
			storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_items SET namedby = NULL WHERE id = $1`, id)
		}, "imdb tt0000010"},
		"a TVDB id of no maker alone": {func(t *testing.T, h *household, id string) {
			storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemexternalids SET source = 'tvdb', externalid = '7010', setby = NULL
				WHERE item_id = $1 AND source = 'imdb'`, id)
			storetest.Exec(t, h.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id)
			storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_items SET namedby = NULL WHERE id = $1`, id)
		}, "tvdb 7010"},
		"a person's IMDb id alone": {func(t *testing.T, h *household, id string) {
			storetest.Exec(t, h.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id)
			storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_itemexternalids SET setby = 'person' WHERE item_id = $1`, id)
		}, "imdb tt0000010 person"},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			c.make(t, h, id)
			h.put(t, cellarNFO, nfo(tmdbID("11")))
			h.scanAll(t)
			h.enrich(t, id)
			got := idsBy(t, h.st, id)
			if c.ids == moved {
				got = column(t, h.st, `SELECT concat_ws(' ', source, externalid, setby) FROM com_nalet_katalog_itemexternalids
					WHERE item_id = $1 AND source = 'tmdb'`, id)
			}
			if got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
		})
	}
}

// An answer that is not there is none: a 404 of the look-up by an id is a
// failure of it.
func TestLC11A404OfTheLookUpIsNoAnswer(t *testing.T) {
	for name, matched := range map[string]bool{"a new title": false, "a matched title": true} {
		t.Run(name, func(t *testing.T) {
			var h *household
			var id, ids string
			if matched {
				h, id = filmFound(t)
				ids = cellarIDs
			} else {
				h = newHousehold(t, configNone)
				h.put(t, cellarMKV, "video")
				h.scanAll(t)
				id = h.item(t, cellarMKV)
			}
			h.db.failing("/3/find/tt0000011", 404)
			h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
			h.scanAll(t)
			h.enrich(t, id)
			if got := idsBy(t, h.st, id); got != ids || h.step(t, id) != "failed" {
				t.Errorf("its ids %q, step %q, want %q failed", got, h.step(t, id), ids)
			}
		})
	}
}

// A match by an IMDb id alone, as one through OMDb, that gets a TMDB id is
// looked up anew.
func TestLC11AMatchByAnIMDbIDAloneIsLookedUpAnew(t *testing.T) {
	byIMDb := func(t *testing.T) (*household, string) {
		h, id := filmFound(t)
		storetest.Exec(t, h.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id)
		return h, id
	}
	t.Run("a TMDB id", func(t *testing.T) {
		h, id := byIMDb(t)
		h.put(t, cellarNFO, nfo(tmdbID("11")))
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got := h.is(t, id); got != meadowIs {
			t.Errorf("is %q, want %q", got, meadowIs)
		}
	})
	t.Run("its own IMDb id", func(t *testing.T) {
		h, id := byIMDb(t)
		h.put(t, cellarNFO, nfo(imdbID11("tt0000010")))
		h.scanAll(t)
		h.noAsk(t)
		if got, want := idsBy(t, h.st, id), "imdb tt0000010 details"; got != want {
			t.Errorf("its ids %q, want %q", got, want)
		}
	})
	t.Run("an IMDb id nobody knows", func(t *testing.T) {
		h, id := byIMDb(t)
		h.put(t, cellarNFO, nfo(imdbID11("tt0000404")))
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got, want := idsBy(t, h.st, id), "imdb tt0000010 file"; got != want {
			t.Errorf("its ids %q, want %q", got, want)
		}
		h.says(t, id, "the IMDb id tt0000404 of ", "the match stays")
	})
}

// A title without a match takes each id its file gives anew, and is asked again
// whether it was not found or could not be asked.
func TestLC11ATitleWithoutAMatchTakesTheFilesNewID(t *testing.T) {
	h := newHousehold(t, configNone)
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(imdbID11("tt0000404")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	for i, c := range []struct{ file, ids, step string }{
		{nfo(imdbID11("tt0000405")), "imdb tt0000405 details-unknown", "skipped"},
		{nfo(tvdbID11("70")) + " ", "tvdb 70 details-unknown", "skipped"},
	} {
		h.put(t, cellarNFO, c.file)
		h.scanAll(t)
		h.enrichAsked(t, 1)
		if got := idsBy(t, h.st, id); got != c.ids || h.step(t, id) != c.step {
			t.Errorf("change %d: %q %q, want %q %q", i, got, h.step(t, id), c.ids, c.step)
		}
	}
	h.db.failing("/3/find/71", 500)
	h.put(t, cellarNFO, nfo(tvdbID11("71")))
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got, want := h.step(t, id), "failed"; got != want {
		t.Fatalf("its step %q, want %q", got, want)
	}
	h.put(t, cellarNFO, nfo(tmdbID("11"), "<plot>again</plot>"))
	h.scanAll(t)
	h.enrichAsked(t, 1)
	if got, want := idsBy(t, h.st, id), "tmdb 11 details"; got != want || h.match(t, id) != store.MatchMatched {
		t.Errorf("after a failed step: %q %q, want %q", got, h.match(t, id), want)
	}
}

// An id TMDB knows none of stays where the title is handed over meanwhile with
// another source's.
func TestLC11AnUnknownIDStaysBesideAHandOver(t *testing.T) {
	h := newHousehold(t, configNone)
	h.db.details("movie/10", map[string]any{"imdb_id": "tt0000010"})
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(imdbID11("tt0000404")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	handOver(t, h.st, id, "tmdb", "10")
	h.enrich(t, id)
	if got, want := idsBy(t, h.st, id), "imdb tt0000404 details-unknown | tmdb 10 handover"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
}

// Whoever has a say while TMDB is asked about a file's id has the last word.
func TestLC11ASayWhileTheIDIsAskedForStands(t *testing.T) {
	for at, path := range map[string]string{"the look-up by the id": "/3/find/tt0000011", "the match read": "/3/movie/11"} {
		for who, c := range map[string]struct {
			say func(t *testing.T, h *household, id string)
			ids string
		}{
			"matched by hand": {func(t *testing.T, h *household, id string) { identify(t, h.s, id, 10) },
				"imdb tt0000010 | tmdb 10 person"},
			"locked": {func(t *testing.T, h *household, id string) {
				yes := true
				h.update(t, id, store.ItemWrite{MetadataLocked: &yes})
			}, cellarIDs},
		} {
			t.Run(who+" at "+at, func(t *testing.T) {
				h, id := filmFound(t)
				h.db.found["movie imdb_id tt0000011"] = 11
				h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
				h.scanAll(t)
				<-h.asked
				arrived, release := h.db.hold(path)
				defer release()
				done := make(chan struct{})
				go func() {
					defer close(done)
					h.s.EnrichAfterFile(context.Background(), id)
				}()
				<-arrived
				c.say(t, h, id)
				release()
				<-done
				if got := idsBy(t, h.st, id); got != c.ids {
					t.Errorf("its ids %q, want %q", got, c.ids)
				}
				if got := h.is(t, id); got != cellarIs {
					t.Errorf("is %q, want %q", got, cellarIs)
				}
			})
		}
	}
	t.Run("locked, a title without a match", func(t *testing.T) {
		h := newHousehold(t, configNone)
		h.db.found["movie imdb_id tt0000011"] = 11
		h.put(t, cellarMKV, "video")
		h.put(t, cellarNFO, nfo(imdbID11("tt0000011")))
		h.scanAll(t)
		id := h.item(t, cellarMKV)
		arrived, release := h.db.hold("/3/find/tt0000011")
		defer release()
		done := make(chan struct{})
		go func() {
			defer close(done)
			h.s.EnrichAfterFile(context.Background(), id)
		}()
		<-arrived
		yes := true
		h.update(t, id, store.ItemWrite{MetadataLocked: &yes})
		release()
		<-done
		if got := idsBy(t, h.st, id); got != "" {
			t.Errorf("its ids %q, want none", got)
		}
	})
}

// A person's say counts also where the title had a match by an IMDb id alone, or
// none, and where the file's id confirms one.
func TestLC11AHandMatchWhileAskingStandsForEveryKindOfMatch(t *testing.T) {
	for name, c := range map[string]struct {
		title func(t *testing.T) (*household, string)
		file  string
		at    string
		hand  int64
		ids   string
	}{
		"by an IMDb id alone": {func(t *testing.T) (*household, string) {
			h, id := filmFound(t)
			storetest.Exec(t, h.st, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND source = 'tmdb'`, id)
			return h, id
		}, nfo(tmdbID("11")), "/3/movie/11", 10, "imdb tt0000010 | tmdb 10 person"},
		"none": {func(t *testing.T) (*household, string) {
			h := newHousehold(t, configNone)
			h.put(t, cellarMKV, "video")
			h.scanAll(t)
			return h, h.item(t, cellarMKV)
		}, nfo(imdbID11("tt0000011")), "/3/find/tt0000011", 10, "tmdb 10 person"},
		"one the file's id confirms": {filmFound, nfo(tmdbID("12"), imdbID11("tt0000010")), "/3/find/tt0000010", 10,
			"imdb tt0000010 | tmdb 10 person"},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := c.title(t)
			h.db.found["movie imdb_id tt0000011"] = 11
			h.db.found["movie imdb_id tt0000010"] = 10
			arrived, release := h.db.hold(c.at)
			defer release()
			h.put(t, cellarNFO, c.file)
			h.scanAll(t)
			done := make(chan struct{})
			go func() {
				defer close(done)
				h.s.EnrichAfterFile(context.Background(), id)
			}()
			<-arrived
			identify(t, h.s, id, c.hand)
			release()
			<-done
			if got := idsBy(t, h.st, id); got != c.ids {
				t.Errorf("its ids %q, want %q", got, c.ids)
			}
		})
	}
}

// An id another title got while TMDB was asked is not given to a second one.
func TestLC11AnIDTakenWhileAskingIsNotGivenTwice(t *testing.T) {
	// Held at the match read: by a TMDB id that asks whether there is one, by
	// an IMDb id what writes its texts.
	for name, file := range map[string]string{"asked for": tmdbID("11"), "read": imdbID11("tt0000011")} {
		t.Run(name, func(t *testing.T) {
			h, id := filmFound(t)
			h.db.found["movie imdb_id tt0000011"] = 11
			h.put(t, meadowMKV, "other video")
			h.scanAll(t)
			meadow := h.item(t, meadowMKV)
			arrived, release := h.db.hold("/3/movie/11")
			defer release()
			h.put(t, cellarNFO, nfo(file))
			h.scanAll(t)
			done := make(chan struct{})
			go func() {
				defer close(done)
				h.s.EnrichAfterFile(context.Background(), id)
			}()
			<-arrived
			storetest.Exec(t, h.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
				VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '11')`, meadow)
			release()
			<-done
			if got := idsBy(t, h.st, id); got != cellarIDs {
				t.Errorf("its ids %q, want %q", got, cellarIDs)
			}
			if got := h.is(t, id); got != cellarIs {
				t.Errorf("is %q, want %q", got, cellarIs)
			}
		})
	}
}

// heldAside holds the ids' table so that it is read and not written, runs the
// two until both wait, and lets them go.
func (h *household) heldAside(t *testing.T, one, other func()) {
	t.Helper()
	ctx := context.Background()
	gate, err := h.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(ctx) }()
	var holder int32
	if err := gate.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(ctx, `LOCK TABLE com_nalet_katalog_itemexternalids IN EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 2)
	for _, run := range []func(){one, other} {
		go func() {
			defer func() { done <- struct{}{} }()
			run()
		}()
	}
	// Each waits for the table, or for the one that does.
	for waiting, until := "", time.Now().Add(20*time.Second); waiting != "2"; {
		if time.Now().After(until) {
			t.Errorf("%s of the two wait", waiting)
			break
		}
		time.Sleep(20 * time.Millisecond)
		waiting = column(t, h.st, `WITH first AS (SELECT pid FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))
			SELECT count(*)::text FROM pg_stat_activity a WHERE a.pid IN (SELECT pid FROM first)
				OR pg_blocking_pids(a.pid) && ARRAY(SELECT pid FROM first)`, holder)
	}
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	<-done
	<-done
}

// Two titles look up one id at the same moment, each before the other has
// written: one gets it, and the other keeps what it had and says why.
func TestLC11TwoLookUpsAtOnceGiveAnIDToOneTitle(t *testing.T) {
	films := func(t *testing.T) (*household, []string, []string) {
		h := newHousehold(t, configNone)
		h.db.movie(12, "A Third")
		h.put(t, cellarMKV, "video")
		h.put(t, meadowMKV, "other video")
		h.scanAll(t)
		return h, []string{h.item(t, cellarMKV), h.item(t, meadowMKV)}, []string{cellarNFO, meadowNFO}
	}
	shows := func(t *testing.T) (*household, []string, []string) {
		h, a, b := twoShows(t)
		h.db.tv(12, "A Third")
		return h, []string{a, b}, []string{lane + "tvshow.nfo", court + "tvshow.nfo"}
	}
	for name, c := range map[string]struct {
		titles  func(t *testing.T) (*household, []string, []string)
		matched bool
		said    string
	}{
		"two new films":     {films, false, "not given to a second title"},
		"two matched films": {films, true, "the match stays"},
		"two new shows":     {shows, false, "not given to a second title"},
		"two matched shows": {shows, true, "the match stays"},
	} {
		t.Run(name, func(t *testing.T) {
			h, ids, files := c.titles(t)
			had := make([]string, 2)
			for i, id := range ids {
				if c.matched {
					h.enrich(t, id)
				}
				had[i] = idsBy(t, h.st, id)
			}
			for _, file := range files {
				if strings.HasSuffix(file, "tvshow.nfo") {
					h.put(t, file, "<tvshow>"+tmdbID("12")+"</tvshow>")
				} else {
					h.put(t, file, nfo(tmdbID("12")))
				}
			}
			h.scanAll(t)
			look := func(id string) func() {
				return func() {
					if _, _, err := h.s.EnrichOne(context.Background(), id); err != nil {
						t.Error(err)
					}
				}
			}
			h.heldAside(t, look(ids[0]), look(ids[1]))
			got := 0
			if !strings.Contains(idsBy(t, h.st, ids[got]), "tmdb 12 ") {
				got = 1
			}
			lost := 1 - got
			if winner := idsBy(t, h.st, ids[got]); !strings.Contains(winner, "tmdb 12 ") {
				t.Errorf("neither has it: %q", winner)
			}
			if now := idsBy(t, h.st, ids[lost]); now != had[lost] {
				t.Errorf("the other's ids %q, had %q", now, had[lost])
			}
			h.says(t, ids[lost], "the TMDB id 12 of ", "is item "+ids[got]+"'s", c.said)
		})
	}
}

// A file read while its matched title is refreshed is followed by that look-up.
func TestLC11AnIDReadWhileATitleIsRefreshedSettlesIt(t *testing.T) {
	h, id := filmFound(t)
	arrived, release := h.db.hold("/3/movie/10")
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, _, err := h.s.EnrichOne(context.Background(), id); err != nil {
			t.Error(err)
		}
	}()
	<-arrived
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	release()
	<-done
	if got := h.is(t, id); got != meadowIs {
		t.Errorf("is %q, want %q", got, meadowIs)
	}
}

// A person's words count for more than an id written while they were searched.
func TestLC11WordsCountForMoreThanAnIDWrittenMeanwhile(t *testing.T) {
	h := newHousehold(t, configNone)
	h.put(t, cellarMKV, "video")
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	arrived, release := h.db.hold("/3/search/movie")
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, _, err := h.s.IdentifyOne(context.Background(), id, "Dark Cellar", nil); err != nil {
			t.Error(err)
		}
	}()
	<-arrived
	storetest.Exec(t, h.st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES (gen_random_uuid()::varchar, $1, 'tmdb', '404', 'details-unknown')`, id)
	release()
	<-done
	if got, want := idsBy(t, h.st, id), "tmdb 10 person"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
}

// Where TMDB answers an id and not yet its title, the title is not matched.
func TestLC11AFetchThatFailsLeavesNoMatch(t *testing.T) {
	h := newHousehold(t, configNone)
	h.db.failing("/3/movie/11", 500)
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("11")))
	h.scanAll(t)
	id := h.item(t, cellarMKV)
	h.enrich(t, id)
	// Also of a field nobody noted a source of, as one written before sources
	// were.
	storetest.Exec(t, h.st, `UPDATE com_nalet_katalog_items SET fieldsources = '{}' WHERE id = $1`, id)
	sources, err := h.st.FieldSourcesOf(context.Background(), id)
	if got, want := h.step(t, id), "failed"; got != want || err != nil || sources[details.Title] != store.SourceFileName {
		t.Errorf("its step %q, its title %q (%v)", got, sources[details.Title], err)
	}
	if got, want := idsBy(t, h.st, id), "tmdb 11 details"; got != want {
		t.Errorf("its ids %q, want %q", got, want)
	}
}

// The look-ups scans ask for go one at a time.
func TestLC11ScansAskOneLookUpAtATime(t *testing.T) {
	h := newHousehold(t, configNone)
	h.db.found["movie imdb_id tt0000011"] = 11
	h.put(t, cellarMKV, "video")
	h.put(t, cellarNFO, nfo(tmdbID("10")))
	h.put(t, meadowMKV, "other video")
	h.put(t, meadowNFO, nfo(imdbID11("tt0000011")))
	h.scanAll(t)
	cellar, meadow := h.item(t, cellarMKV), h.item(t, meadowMKV)
	arrived, release := h.db.hold("/3/movie/10")
	defer release()
	done := make(chan struct{}, 2)
	after := func(id string) {
		h.s.EnrichAfterFile(context.Background(), id)
		done <- struct{}{}
	}
	go after(cellar)
	<-arrived
	go after(meadow)
	time.Sleep(300 * time.Millisecond)
	if asked := h.db.calls("/3/find/"); len(asked) != 0 {
		t.Errorf("asked while another look-up of a scan ran: %v", asked)
	}
	release()
	<-done
	<-done
	if asked := h.db.calls("/3/find/"); len(asked) == 0 {
		t.Error("the second was never asked")
	}
}
