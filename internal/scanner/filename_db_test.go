package scanner

import (
	"context"
	"fmt"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// Change K.C6 of the specification: what the name of a title's file says, for a
// field given back. Every title here is made up.

func (f *legacy) named(t *testing.T, id string) string {
	t.Helper()
	n, err := f.s.NameFields(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	year := "-"
	if n.Year != nil {
		year = fmt.Sprint(*n.Year)
	}
	return n.Title + "|" + year
}

func only(t *testing.T, st *store.Store, sql string, args ...any) string {
	t.Helper()
	var s string
	if err := st.Pool().QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
	return s
}

const theShow = `SELECT id FROM com_nalet_katalog_items WHERE type = 'series'`

// K.C6: a film and an episode are named by their file as a scan names them,
// whatever they are called since; a film whose original the library named anew by
// what the original was called; one without a file by nothing.
func TestKC6WhatAFilesNameSays(t *testing.T) {
	st := storetest.Open(t)
	f := newLegacy(t, st)
	f.write(t, "movies/A Lamp (2019)/A.Lamp.2019.1080p.mkv")
	f.write(t, "series/Lamp St (2005)/Lamp St S01E02 The Wick.mkv")
	f.scan(t)
	film := f.itemOf(t, "movies/A Lamp (2019)/A.Lamp.2019.1080p.mkv")
	episode := f.itemOf(t, "series/Lamp St (2005)/Lamp St S01E02 The Wick.mkv")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Typed', sorttitle = 'typed', year = 1950`)
	for what, c := range map[string][2]string{"the film": {film, "A Lamp|2019"}, "the episode": {episode, "The Wick|-"},
		"its show": {only(t, st, theShow), "Lamp St|2005"}, "no item": {"none", "|-"}} {
		if got := f.named(t, c[0]); got != c[1] {
			t.Errorf("%s is named %q, want %q", what, got, c[1])
		}
	}

	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET path = '/library/movies/x/versions/1/original.mkv' WHERE item_id = $1`, film)
	if got := f.named(t, film); got != "|-" {
		t.Errorf("a file the library named says %q", got)
	}
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, arrivalpath, sizebytes)
		VALUES ('s', $1, 'Old.Lamp.2018.mkv', '/library/movies/x/versions/1/original.mkv', 1)`, film)
	if got := f.named(t, film); got != "Old Lamp|2018" {
		t.Errorf("an original the library named anew: %q", got)
	}
	storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemsources`)
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_playbackassets SET path = '/packages/A.Package.mkv', kind = 'packaged' WHERE item_id = $1`, film)
	if got := f.named(t, film); got != "|-" {
		t.Errorf("a package names it %q", got)
	}
}

// K.C6: a show is named by the folder the scanner made it under, in the default
// folder and in an added one, and a show handed over by the folder it is in.
func TestKC6WhatNamesAShow(t *testing.T) {
	for _, where := range []string{"series/", "cartoons/"} {
		t.Run(where, func(t *testing.T) {
			st := storetest.Open(t)
			f := newLegacy(t, st)
			if where == "cartoons/" {
				f = newShare(t, st)
				addFolder(t, st, "cartoons", "shows", "/media/cartoons")
			}
			f.write(t, where+"Lamp St (2005)/Season 1/Lamp St S01E01.mkv")
			f.scan(t)
			show := only(t, st, theShow)
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET title = 'Lamp Street', sorttitle = 'lamp street' WHERE id = $1`, show)
			if got := f.named(t, show); got != "Lamp St|2005" {
				t.Errorf("the show is named %q", got)
			}
			if where == "series/" {
				storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET scantitle = 'handed over' WHERE id = $1`, show)
				if got := f.named(t, show); got != "Lamp St|2005" {
					t.Errorf("a show of another name is named %q", got)
				}
			}
			storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET scantitle = 'lamp st' WHERE id = $1`, show)
			storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_playbackassets`)
			if got := f.named(t, show); got != "lamp st|-" {
				t.Errorf("a show without files is named %q", got)
			}
		})
	}
}

// K.C6: a show whose title an admin wrote, or gave back, is found again by its
// folder: it stays one.
func TestKC6AShowsTitleWrittenLeavesItOneShow(t *testing.T) {
	st := storetest.Open(t)
	f := newLegacy(t, st)
	f.write(t, "series/Lamp St/Lamp St S01E01.mkv")
	f.scan(t)
	// As a show made before the scanner kept the name.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_items SET scantitle = NULL`)
	show := only(t, st, theShow)
	for i, w := range []store.FieldsWrite{
		{Set: []string{store.HandSortTitle}, SortTitle: "street of lamps"},
		{Set: []string{details.Title}, Title: "Street Of Lamps"},
		{Back: []string{details.Title, store.HandSortTitle}},
	} {
		match := &store.MatchFields{Title: "Lamp Street"}
		var err error
		if match.Of, err = store.MatchOf(context.Background(), st.Pool(), show); err != nil {
			t.Fatal(err)
		}
		if _, err := st.WriteFields(context.Background(), show, w, true, store.NameFields{}, match); err != nil {
			t.Fatal(err)
		}
		f.write(t, fmt.Sprintf("series/Lamp St/Lamp St S01E0%d.mkv", i+2))
		f.scan(t)
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_items WHERE type = 'series'`); n != 1 {
			t.Fatalf("after write %d there are %d shows: %s", i, n, showsOf(t, st))
		}
	}
	if got, want := showsOf(t, st), "Lamp Street|lamp st|4"; got != want {
		t.Errorf("shows %q, want %q", got, want)
	}
}
