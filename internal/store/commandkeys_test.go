package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A call that still says it runs keeps its key past the time a key is kept:
// another call of it is told that the first runs, and is not carried out.
func TestTheKeyOfARunningCallIsKept(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	k := store.CommandKey{Caller: "person:a", Key: "k1", Request: "r", Command: "catalog rework", By: "a"}
	claim := func(holder string) store.KeyState {
		t.Helper()
		state, _, err := st.ClaimCommandKey(ctx, k, holder, time.Minute, 7*24*time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		return state
	}
	if state := claim("h1"); state != store.KeyTaken {
		t.Fatalf("the first claim: %d", state)
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_commandkeys SET startedat = now() - interval '8 days', seenat = now()`)
	if state := claim("h2"); state != store.KeyRunning {
		t.Errorf("a running call's key, 8 days old: %d, want it running", state)
	}
	// One that says nothing any more is as old as it says, and goes.
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_commandkeys SET seenat = now() - interval '2 minutes'`)
	if state := claim("h3"); state != store.KeyTaken {
		t.Errorf("a broken call's key, 8 days old: %d, want it free", state)
	}
}

// Only the execution that claimed a key keeps its answer: another's is
// refused, and the key stays as it is.
func TestAnAnswerOfAnotherExecutionIsNotKept(t *testing.T) {
	st := storetest.Open(t)
	ctx := context.Background()
	k := store.CommandKey{Caller: "person:a", Key: "k1", Request: "r", Command: "catalog rework", By: "a"}
	if state, _, err := st.ClaimCommandKey(ctx, k, "h1", time.Minute, time.Hour); err != nil || state != store.KeyTaken {
		t.Fatalf("the claim: %d %v", state, err)
	}
	if err := st.AnswerCommandKey(ctx, k, "h2", store.CommandAnswer{Status: 200, Body: []byte("another's")}); err == nil {
		t.Error("another execution's answer was kept")
	}
	if err := st.BreakCommandKey(ctx, k, "h2"); err != nil {
		t.Fatal(err)
	}
	if state, _, err := st.ClaimCommandKey(ctx, k, "h3", time.Minute, time.Hour); err != nil || state != store.KeyRunning {
		t.Errorf("after another's answer and break: %d %v, want it running", state, err)
	}
	if err := st.AnswerCommandKey(ctx, k, "h1", store.CommandAnswer{Status: 200, Body: []byte("its own")}); err != nil {
		t.Fatal(err)
	}
	state, a, err := st.ClaimCommandKey(ctx, k, "h4", time.Minute, time.Hour)
	if err != nil || state != store.KeyAnswered || string(a.Body) != "its own" {
		t.Errorf("answered: %d %q %v", state, a.Body, err)
	}
}
