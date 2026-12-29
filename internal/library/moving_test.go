package library

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A folder that lay where a move brought its title goes from the trash once the
// title is seen at its own place, or was removed: never while that can't be told.
func TestL_C27_WhatAMovePutIntoTheTrash(t *testing.T) {
	s := newStored(t)
	s.set(t, SettingOriginals, OriginalsKeep)
	long := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	aside := func(id string) string {
		dir := s.fast.MovedDir(long, id, NewID())
		librarytest.Write(t, filepath.Join(dir, "versions", ltVersion, "original.mkv"), []byte("x"))
		return dir
	}
	const unknown = "9f9f9f9f-0000-4000-8000-000000000009"
	of, none := aside(ltFilm), aside(unknown)
	record := filepath.Join(s.fast.MovieDir(ltFilm), ItemFile)
	librarytest.Write(t, record, []byte(`{}`))
	moveTo(t, record, record+".away")
	s.pass(t)
	if !exists(of) || !exists(none) {
		t.Fatal("a folder went while its title's record is not there, or its title is not known")
	}
	back := storagetest.Ways[0].Take(t, s.two, s.two.Fast)
	s.pass(t)
	back()
	if !exists(of) {
		t.Fatal("a folder went while its storage was away")
	}
	moveTo(t, record+".away", record)
	s.pass(t)
	if exists(of) || !exists(none) {
		t.Errorf("its title is there, and the folder too: %v; of a title nobody knows it went: %v", exists(of), !exists(none))
	}
	s.execSQL(t, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby) VALUES ($1, 'movie', 'A Film', 'ada')`, unknown)
	s.pass(t)
	if exists(none) {
		t.Error("the folder of a title that was removed is there still")
	}
	for name, want := range map[string]string{"moved-" + ltFilm + "-0a0a0a0a": ltFilm, "moved-" + ltFilm: ltFilm, "moved-x": "", ltFilm: "", "moved-": ""} {
		if id, _ := movedAside(name); id != want {
			t.Errorf("%s is of %q", name, id)
		}
	}
}

// What was written into the folder a title left while it was switched is written
// again at its new place.
func TestL_C27_AProjectionOfATitleThatMoved(t *testing.T) {
	c := newRetryCatalog(t)
	storetest.Exec(t, c.st, `INSERT INTO com_nalet_katalog_storages (id, name, newtitles, leavefree, whenfull)
		VALUES ($1, 'fast', false, 5, 'wait')`, storagetest.FastID)
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	c.change(t, fxFilm)
	c.later()
	was := projecting
	t.Cleanup(func() { projecting = was })
	projecting = func(string) {
		if _, err := c.st.Pool().Exec(context.Background(), `UPDATE com_nalet_katalog_items SET storage_id = $2, libraryprojectedat = NULL WHERE id = $1`,
			fxFilm, storagetest.FastID); err != nil {
			t.Error(err)
		}
	}
	if _, _, err := c.pass(t); err != nil {
		t.Fatal(err)
	}
	if !c.behind(t, fxFilm) {
		t.Error("a title that moved while its texts were written counts as written")
	}
}

func TestL_C27_TheSettings(t *testing.T) {
	for v, ok := range map[string]bool{"": true, "0": true, "40": true, "-1": false, "x": false, "1.5": false, "99999999": false} {
		if err := CheckSetting(SettingMoveRate, v); (err == nil) != ok {
			t.Errorf("the rate %q: %v", v, err)
		}
	}
	for v, ok := range map[string]bool{"": true, "23:00-07:00": true, "at night": false, "25:00-07:00": false} {
		if err := CheckSetting(SettingMoveWindow, v); (err == nil) != ok {
			t.Errorf("the hours %q: %v", v, err)
		}
	}
	s := Defaults()
	if s.MoveRate != 40 || s.MoveWindow != "" || len(s.Problems) != 0 {
		t.Errorf("without a setting: %d, %q", s.MoveRate, s.MoveWindow)
	}
	s.set(SettingMoveRate, "0")
	s.set(SettingMoveWindow, "23:00-07:00")
	if s.MoveRate != 0 || s.MoveWindow != "23:00-07:00" || len(s.Problems) != 0 {
		t.Errorf("set: %d, %q, %v", s.MoveRate, s.MoveWindow, s.Problems)
	}
	s.set(SettingMoveRate, "quick")
	s.set(SettingMoveWindow, "at night")
	if _, err := ParseWindow(s.MoveWindow); s.MoveRate != 0 || err == nil || len(s.Problems) != 2 {
		t.Errorf("what can't be read: %d, %q, %v", s.MoveRate, s.MoveWindow, s.Problems)
	}
}
