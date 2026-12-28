package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// A worker says the volume it lacks by its name alone: with anything behind or
// before it, it is a text like any.
func TestL_C39_WhatSaysAVolumeIsNotMounted(t *testing.T) {
	for details, want := range map[string]string{
		"waits_for=not-mounted:fast":     "not-mounted:fast",
		"waits_for=not-mounted:fast-2":   "not-mounted:fast-2",
		"waits_for=not-mounted:fast; x":  "",
		"waits_for=not-mounted:fast x":   "",
		"waits_for=not-mounted:fast\n":   "",
		"waits_for=not-mounted:fast:/x":  "",
		"waits_for=not-mounted:":         "",
		"waits_for=not-mounted:Fast":     "",
		" waits_for=not-mounted:fast":    "",
		"x; waits_for=not-mounted:fast":  "",
		"waits_for=room":                 "",
		"not-mounted:fast":               "",
		"waits_for=not-mounted:fast,two": "",
	} {
		if got := store.SaysNotMounted(details); got != want {
			t.Errorf("%q says %q, want %q", details, got, want)
		}
	}
}

// What a worker that can't run its step now leaves an extra in: one that is
// encoded stays so. A step the extra is not at leaves it.
func TestL_C39_WhereAnExtraIsPutBackTo(t *testing.T) {
	const x = "1b5c2a8e-0000-4000-8000-000000000001"
	st, ctx := storetest.Open(t), context.Background()
	storetest.AddItem(t, st, "m1", "movie", "A Film", "")
	for _, c := range []struct {
		step, state, want string
		attempts          int // of two
	}{
		{store.ExtraStepTranscode, model.ExtraQueued, model.ExtraPending, 2},
		{store.ExtraStepTranscode, model.ExtraTranscoding, model.ExtraPending, 1},
		{store.ExtraStepTranscode, model.ExtraTranscoded, model.ExtraTranscoded, 2}, // it was to announce it again
		{store.ExtraStepTranscode, model.ExtraPackaging, "", 2},
		{store.ExtraStepPackage, model.ExtraTranscoded, model.ExtraTranscoded, 2},
		{store.ExtraStepPackage, model.ExtraPackaging, model.ExtraTranscoded, 2},
		{store.ExtraStepPackage, model.ExtraQueued, "", 2},
		{store.ExtraStepPackage, model.ExtraTranscoding, "", 2},
		{store.ExtraStepPackage, model.ExtraReady, "", 2},
		{store.ExtraStepPackage, model.ExtraFailed, "", 2},
	} {
		storetest.Exec(t, st, `DELETE FROM com_nalet_katalog_itemextras`)
		storetest.Exec(t, st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, sourcepath, state, attempts, failures, dispatchedat)
			VALUES ($1, 'm1', 'trailer', 'Trailer', 'api', '/extras/trailer.mov', $2, 2, 1, now())`, x, c.state)
		got, err := st.ExtraSentBack(ctx, x, c.step, time.Minute)
		if err != nil || got != c.want {
			t.Errorf("%s of one %s: %q, %v; want %q", c.step, c.state, got, err, c.want)
		}
		state, due, sent := c.want, 1, 0
		if state == "" {
			state, due, sent = c.state, 0, 1
		}
		if n := storetest.Count(t, st, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE state = $1 AND attempts = $2 AND failures = 1
			AND (nextretryat > now())::int IS NOT DISTINCT FROM NULLIF($3::int, 0) AND (dispatchedat IS NOT NULL)::int = $4`, state, c.attempts, due, sent); n != 1 {
			t.Errorf("%s of one %s: it is not %s with %d attempts", c.step, c.state, state, c.attempts)
		}
	}
	storetest.Exec(t, st, `UPDATE com_nalet_katalog_itemextras SET state = 'packaging', removedat = now()`)
	if got, err := st.ExtraSentBack(ctx, x, store.ExtraStepPackage, time.Minute); got != "" || err != nil {
		t.Errorf("a removed one: %q, %v", got, err)
	}
}
