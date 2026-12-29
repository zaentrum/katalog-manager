package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

func finishedTo(name string) store.StorageChange { return store.StorageChange{FinishedTo: &name} }

// goTo is where the finished titles of each storage go, by the storages' names.
func goTo(t *testing.T, st *store.Store) map[string]string {
	t.Helper()
	all, err := st.Storages(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range all {
		out[r.Name] = r.FinishedTo
	}
	return out
}

func refusedWith(err error) string {
	var no *storage.Refused
	if errors.As(err, &no) {
		return no.Code + " " + no.Message
	}
	return fmt.Sprint(err)
}

// Migration 087 changes no storage and no move, and may be run again. Before it no
// title moves and no storage passes its own on, and the rest goes on.
func TestMigration087_L_C31(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	storetest.AddItem(t, st, "m1", "movie", "Sintel", "")
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_storages DROP COLUMN finishedto`)
	storetest.Exec(t, st, `ALTER TABLE com_nalet_katalog_storagemoves DROP COLUMN orderedby`)
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", askedby) VALUES ('old', 'm1', 'a', 'b', 'ada')`)
	if got := goTo(t, st); got["media"] != "stay" || len(got) != 3 {
		t.Errorf("without the migration: %v", got)
	}
	if err := st.UpdateStorage(ctx, "media", finishedTo("fast")); !errors.Is(err, store.ErrNoStorages) {
		t.Errorf("set without the migration: %v", err)
	}
	seven := 7
	if err := st.UpdateStorage(ctx, "media", store.StorageChange{LeaveFree: &seven}); err != nil {
		t.Errorf("another field without the migration: %v", err)
	}
	if ok, err := st.StorageMovesReady(ctx); err != nil || ok {
		t.Errorf("titles move without the migration: %v", err)
	}
	if err := st.RemoveStorage(ctx, "large"); err != nil {
		t.Errorf("taken out without the migration: %v", err)
	}
	for range 2 {
		if err := st.EnsureFinishedTo(ctx); err != nil {
			t.Fatal(err)
		}
	}
	storetest.Exec(t, st, migrations.FinishedTo)
	if got := goTo(t, st); got["media"] != "stay" || got["fast"] != "stay" {
		t.Errorf("after it: %v", got)
	}
	all, err := st.MovesIn(ctx, store.MoveWaiting)
	if err != nil || len(all) != 1 || all[0].By != store.ByAdmin || all[0].AskedBy != "ada" {
		t.Errorf("a move from before it: %+v, %v", all, err)
	}
	// What a catalog from before it orders is an admin's.
	storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to") VALUES ('new', 'm2', 'a', 'b')`)
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storagemoves WHERE orderedby = 'admin'`); n != 2 {
		t.Errorf("%d are an admin's", n)
	}
}

// What finishedTo may name.
func TestL_C31_WhatFinishedToMayName(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	want := func(name, to, want string) {
		t.Helper()
		got := "ok"
		if err := st.UpdateStorage(ctx, name, finishedTo(to)); errors.Is(err, store.ErrNoStorage) {
			got = "none"
		} else if err != nil {
			got = refusedWith(err)
		}
		if got != want {
			t.Errorf("%s to %s: %s, want %s", name, to, got, want)
		}
	}
	want("media", "media", "none")
	want("media", "other", "none")
	want("media", "", "none")
	want("other", "media", "none")
	want("fast", "large", "ok")
	want("media", "fast", "STORAGE_PASSES_ON The storage “fast” passes its finished titles on to “large”.")
	want("large", "media", "STORAGE_PASSES_ON The storage “fast” passes its finished titles on to “large”.")
	want("large", "fast", "STORAGE_PASSES_ON The storage “fast” passes its finished titles on to “large”.")
	want("large", "stay", "ok")
	want("media", "large", "ok") // two may name one
	want("fast", "stay", "ok")
	if got := goTo(t, st); got["media"] != "large" || got["fast"] != "stay" || got["large"] != "stay" {
		t.Errorf("%v", got)
	}
}

// What is asked over all titles of a storage is asked with JIT off, which compiles it for
// longer than it runs, on one connection.
func TestL_C31_TheTitlesAreReadWithJITOff(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	seen := &jitSeen{}
	one := oneConnection(t, st, seen)
	for what, ask := range map[string]func() error{
		"the next one": func() error { _, err := one.NextToGo(ctx, "", nil, 5); return err }, // none: both are asked
		"the count":    func() error { _, err := one.PassingOn(ctx, []string{""}); return err },
		"the page":     func() error { _, _, _, err := one.TitlesToGo(ctx, []string{""}, store.MoveFilter{}); return err },
		"the size":     func() error { _, _, err := one.TitlesBytes(ctx, ""); return err },
	} {
		seen.of()
		if err := ask(); err != nil {
			t.Errorf("%s: %v", what, err)
		}
		if got := seen.of("com_nalet_katalog_items i"); len(got) == 0 || slices.Contains(got, "on") {
			t.Errorf("%s: jit is %v", what, got)
		}
	}
}

// A storage taken out is named by nobody any more, also where one of the name is made
// later, and a name an older catalog left counts for nothing.
func TestL_C31_AStorageTakenOutIsNamedByNobody(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	for _, name := range []string{"media", "fast"} {
		if err := st.UpdateStorage(ctx, name, finishedTo("large")); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.RemoveStorage(ctx, "large"); err != nil {
		t.Fatal(err)
	}
	if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_storages WHERE finishedto = 'stay'`); n != 2 {
		t.Errorf("%d have stay", n)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storages SET finishedto = 'large' WHERE name = 'media'`)
	if got := goTo(t, st); got["media"] != "stay" {
		t.Errorf("a name of none: %v", got)
	}
	if err := st.UpdateStorage(ctx, "fast", finishedTo("media")); err != nil {
		t.Errorf("to one that names none: %v", err)
	}
	if _, err := st.AddStorage(ctx, store.StorageRow{}, store.StorageRow{ID: "d", Name: "large", LeaveFree: 5, WhenFull: "wait"}, "ada"); err != nil {
		t.Fatal(err)
	}
	if got := goTo(t, st); got["media"] != "stay" {
		t.Errorf("a new one of the name gets the titles: %v", got)
	}
}

// A change of the field ends what it had ordered and nobody else's, and the same value
// again only what stayed.
func TestL_C31_WhatAChangeOfTheFieldEnds(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		to   string
		left []string
	}{
		{"stay", []string{"admin", "adminstays", "flow", "moved", "other"}},
		{"large", []string{"admin", "adminstays", "flow", "moved", "other"}},
		{"fast", []string{"admin", "copying", "flow", "moved", "other", "waiting"}},
	} {
		st := storetest.Open(t)
		threeStorages(t, st)
		if err := st.UpdateStorage(ctx, "media", finishedTo("fast")); err != nil {
			t.Fatal(err)
		}
		for id, of := range map[string][4]string{"waiting": {"a", "b", "waiting", "field"}, "copying": {"a", "b", "copying", "field"},
			"stays": {"a", "b", "stays", "field"}, "moved": {"a", "b", "moved", "field"}, "admin": {"a", "b", "waiting", "admin"},
			"adminstays": {"a", "b", "stays", "admin"}, "flow": {"a", "b", "checking", "flow"}, "other": {"c", "b", "waiting", "field"}} {
			storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_storagemoves (id, item_id, "from", "to", state, orderedby) VALUES ($1, $1, $2, $3, $4, $5)`,
				id, of[0], of[1], of[2], of[3])
		}
		if err := st.UpdateStorage(ctx, "media", finishedTo(c.to)); err != nil {
			t.Fatal(err)
		}
		all, _, _, err := st.StorageMoves(ctx, store.MoveFilter{})
		if err != nil {
			t.Fatal(err)
		}
		var left []string
		for _, m := range all {
			left = append(left, m.ID)
		}
		slices.Sort(left)
		if !slices.Equal(left, c.left) {
			t.Errorf("to %s: %v are left, want %v", c.to, left, c.left)
		}
	}
}

// Whose order a move is: the field orders no title that has one, and an order of who goes
// before takes it over.
func TestL_C31_WhoseOrderAMoveIs(t *testing.T) {
	ctx, st := context.Background(), storetest.Open(t)
	threeStorages(t, st)
	if err := st.UpdateStorage(ctx, "media", finishedTo("fast")); err != nil {
		t.Fatal(err)
	}
	order := func(origin, item, to, by string) int {
		t.Helper()
		out, err := st.OrderMovesAs(ctx, origin, to, []store.MoveOrder{{ItemID: item, From: "a"}}, by)
		if err != nil {
			t.Fatal(err)
		}
		return len(out)
	}
	is := func(item, want string) {
		t.Helper()
		all, _, _, err := st.StorageMoves(ctx, store.MoveFilter{Items: []string{item}})
		if err != nil || len(all) != 1 {
			t.Fatalf("%d moves, %v", len(all), err)
		}
		if got := all[0].By + " " + all[0].AskedBy + " " + all[0].To + " " + all[0].State; got != want {
			t.Errorf("%s: %s, want %s", item, got, want)
		}
	}
	order(store.ByField, "m1", "b", "")
	is("m1", "field  b waiting")
	if n := order(store.ByField, "m1", "b", ""); n != 0 {
		t.Errorf("ordered twice by the field: %d", n)
	}
	order(store.ByFlow, "m1", "b", "nightly")
	is("m1", "flow nightly b waiting")
	order(store.ByAdmin, "m1", "b", "ada")
	is("m1", "admin ada b waiting")
	order(store.ByFlow, "m1", "b", "nightly")
	is("m1", "admin ada b waiting")
	order(store.ByAdmin, "m2", "c", "ada")
	if n := order(store.ByField, "m2", "b", ""); n != 0 {
		t.Error("the field takes a title an admin has go elsewhere")
	}
	is("m2", "admin ada c waiting")
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_storagemoves SET state = 'stays', reason = 'damaged', since = '2026-01-02Z' WHERE item_id = 'm1'`)
	version := `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state, dir, completedat) VALUES ($1, 'm1', 'complete', '/v', $2::text::timestamptz)
		ON CONFLICT (id) DO UPDATE SET completedat = EXCLUDED.completedat`
	storetest.Exec(t, st, version, "v", "2026-01-01Z")
	if n := order(store.ByField, "m1", "b", ""); n != 0 {
		t.Error("the field orders a title that stays")
	}
	storetest.Exec(t, st, version, "v", "2026-01-03Z")
	order(store.ByField, "m1", "b", "")
	is("m1", "field  b waiting")
	// In their turn, whenever they were ordered.
	order(store.ByField, "m3", "b", "")
	order(store.ByFlow, "m4", "b", "nightly")
	order(store.ByAdmin, "m5", "b", "ada")
	all, err := st.MovesIn(ctx, store.MoveWaiting)
	if err != nil {
		t.Fatal(err)
	}
	var turn []string
	for _, m := range all {
		turn = append(turn, m.ItemID)
	}
	if want := []string{"m2", "m5", "m4", "m1", "m3"}; !slices.Equal(turn, want) {
		t.Errorf("the turn: %v, want %v", turn, want)
	}
}
