package tmdb

import (
	"context"
	"strconv"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// originalLanguage is what the catalog keeps as the original language of the
// item id, "" for none.
func originalLanguage(t *testing.T, st *store.Store, id string) string {
	t.Helper()
	var got string
	if err := st.Pool().QueryRow(context.Background(),
		`SELECT COALESCE(originallanguage, '') FROM com_nalet_katalog_items WHERE id = $1`, id).Scan(&got); err != nil {
		t.Fatalf("read the original language of %s: %v", id, err)
	}
	return got
}

// Change 12.C10: the catalog keeps the language a title was made in, as the
// reference database says it, spelt as a track's language is.
func Test12_C10EnrichmentKeepsATitlesOriginalLanguage(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "de-DE")
	ctx := context.Background()

	cases := []struct {
		item, typ string
		tmdb      int64
		code      any
		want      string
	}{
		{"m1", "movie", 10, "en", "eng"},
		{"m2", "movie", 11, "cn", "yue"},
		{"m3", "movie", 12, "xx", "zxx"},
		{"m4", "movie", 13, nil, "und"},
		{"s1", "series", 20, "ja", "jpn"},
	}
	for _, c := range cases {
		storetest.AddItem(t, st, c.item, c.typ, "A Title "+c.item, "")
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ($1 || '-x', $1, 'tmdb', $2)`, c.item, strconv.FormatInt(c.tmdb, 10))
		key := "movie/" + strconv.FormatInt(c.tmdb, 10)
		if c.typ == "movie" {
			f.movie(c.tmdb, "A Title "+c.item)
		} else {
			key = "tv/" + strconv.FormatInt(c.tmdb, 10)
			f.tv(c.tmdb, "A Title "+c.item)
		}
		if c.code != nil {
			f.details(key, map[string]any{"original_language": c.code})
		}
		if status, msg, err := s.EnrichOne(ctx, c.item); err != nil || status != statusDone {
			t.Fatalf("enrich %s: %s %s %v", c.item, status, msg, err)
		}
		if got := originalLanguage(t, st, c.item); got != c.want {
			t.Errorf("%s: original language %q, want %q", c.item, got, c.want)
		}
	}

	// A locked title is left as it is.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = 'm1'`)
	f.details("movie/10", map[string]any{"original_language": "fr"})
	if _, _, err := s.EnrichOne(ctx, "m1"); err != nil {
		t.Fatal(err)
	}
	if got := originalLanguage(t, st, "m1"); got != "eng" {
		t.Errorf("a locked title: original language %q, want eng", got)
	}
}

// Change 12.C10: the titles matched before the catalog kept an original
// language are read for it, and nothing else of them is written.
func Test12_C10BackfillReadsTheOriginalLanguageOfTitlesMatchedBefore(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	ctx := context.Background()

	add := func(item, typ, tmdb string) {
		storetest.AddItem(t, st, item, typ, "Kept "+item, "")
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
			VALUES ($1 || '-x', $1, 'tmdb', $2)`, item, tmdb)
	}
	add("m1", "movie", "10")
	add("s1", "series", "20")
	add("gone", "movie", "11")
	add("down", "movie", "12")
	add("locked", "movie", "13")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET metadatalocked = true WHERE id = 'locked'`)
	storetest.AddItem(t, st, "unmatched", "movie", "Unmatched", "")
	f.movie(10, "Another Name")
	f.tv(20, "Another Name")
	f.movie(12, "Another Name")
	f.details("movie/10", map[string]any{"original_language": "de"})
	f.details("tv/20", map[string]any{"original_language": "no"})
	f.details("movie/12", map[string]any{"original_language": "it"})
	f.failing("/3/movie/12", 500)

	read, failed, err := s.backfillOriginalLanguages(ctx)
	if err != nil || read != 3 || failed != 1 {
		t.Fatalf("read %d, failed %d, %v; want 3, 1", read, failed, err)
	}
	for item, want := range map[string]string{"m1": "deu", "s1": "nor", "gone": "und", "down": "", "locked": "", "unmatched": ""} {
		if got := originalLanguage(t, st, item); got != want {
			t.Errorf("%s: original language %q, want %q", item, got, want)
		}
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE title LIKE 'Kept %'`); n != 5 {
		t.Errorf("%d titles kept their name, want 5", n)
	}

	// The next run asks only about what is left.
	f.failing("/3/movie/12", 0)
	f.forget()
	if read, failed, err = s.backfillOriginalLanguages(ctx); err != nil || read != 1 || failed != 0 {
		t.Fatalf("the next run: read %d, failed %d, %v; want 1, 0", read, failed, err)
	}
	if got := originalLanguage(t, st, "down"); got != "ita" {
		t.Errorf("down: original language %q, want ita", got)
	}
	if calls := f.calls("/3/"); len(calls) != 1 {
		t.Errorf("the next run asked %v, want the one title left", calls)
	}
}

// Change 12.C10: a re-match forgets the old match's original language when the
// new one does not say.
func Test12_C10ARematchReplacesTheOriginalLanguage(t *testing.T) {
	st := storetest.Open(t)
	f := newFakeTMDB(t)
	s := newTestService(t, st, f, "en-US")
	ctx := context.Background()
	storetest.AddItem(t, st, "m1", "movie", "A Title", "")
	f.movie(10, "A Title")
	f.movie(11, "A Title")
	f.details("movie/10", map[string]any{"original_language": "fr"})
	for _, c := range []struct {
		tmdb int64
		want string
	}{{10, "fra"}, {11, "und"}} {
		if status, msg, err := s.IdentifyOne(ctx, "m1", "", &c.tmdb); err != nil || status != statusDone {
			t.Fatalf("identify: %s %s %v", status, msg, err)
		}
		if got := originalLanguage(t, st, "m1"); got != c.want {
			t.Errorf("after the match %d: original language %q, want %q", c.tmdb, got, c.want)
		}
	}
}
