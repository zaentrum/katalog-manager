package rest

import (
	"context"
	"log"
	"net/http"
	"slices"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Rooms asks for the room the next step of a title, or of an extra, needs on
// the storage it is kept on, before a worker is given its folders
// (storageops.Service): what it waits for, "" where the room is there.
type Rooms interface {
	StepRoom(ctx context.Context, itemID string) (step, waits string, err error)
	ExtraRoom(ctx context.Context, itemID, extraID string, bytes int64, encoded bool) (waits string, err error)
}

// waitsForRoom answers (503, with why under reason) a worker that asks for the
// record of a title whose storage has no room for its next step, or is away:
// the step waits, no attempt is counted, and the sweep sends it again once the
// room is there (retry.SendWaiting) where the worker asks no more. It reports
// whether it answered.
func (h *Handlers) waitsForRoom(ctx context.Context, w http.ResponseWriter, itemID string) bool {
	if h.d.Storages == nil || !h.d.Cfg.Storages.Several() {
		return false
	}
	step, waits, err := h.d.Storages.StepRoom(ctx, itemID)
	if err == nil && waits != "" {
		log.Printf("getAnalyzeItem: %s is not handed out, its %s waits: %s", itemID, step, waits)
		if step != "" {
			err = h.stepWaits(ctx, itemID, step, waitsFor+waits)
		} else {
			err = h.waitForStorage(ctx, itemID, waits, readingSteps...)
		}
	} else if err == nil && step != "" {
		_, err = h.d.Store.Pool().Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = NULL
			WHERE item_id = $1 AND step = $2 AND details = ANY($3::text[])`, itemID, step,
			[]string{waitsFor + storage.WaitsNoRoom, waitsFor + storage.WaitsAway})
	}
	if err != nil {
		log.Printf("getAnalyzeItem: the room of %s: %v", itemID, err)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return true
	}
	if waits == "" {
		return false
	}
	sayWaits(w, waits)
	return true
}

// stepWaits says on the item's step what it waits for: it is pending, also one a
// worker began, as that one is given no folder and does nothing, and its start
// counts no attempt; it is not sent any more, and heard of now, so that nobody
// takes it for silent. A step there is not yet is made, waiting.
func (h *Handlers) stepWaits(ctx context.Context, itemID, step, details string) error {
	_, err := h.d.Store.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_itemprocessingsteps AS t
			(id, createdat, modifiedat, item_id, step, status, attempts, details)
		SELECT gen_random_uuid()::varchar, now(), now(), i.id, $2::text, 'pending', 0, $3::text
		FROM (SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE) i
		ON CONFLICT (item_id, step) DO UPDATE SET status = 'pending', startedat = NULL, details = excluded.details,
				attempts = GREATEST(t.attempts - CASE WHEN t.status = 'in_progress' THEN 1 ELSE 0 END, 0), modifiedat = now(), dispatchedat = NULL
			WHERE t.status IN ('pending', 'in_progress')`, itemID, step, details)
	return err
}

// readingSteps are the steps that ask for no room: they read the title's
// original, and move it.
var readingSteps = append(slices.Clone(processing.AnalyzerSteps), processing.StepTakeIn)

// waitForStorage puts those of the item's steps that were sent or run back to
// waiting for its storage: no attempt and no failure is counted, and the sweep
// sends them again (retry). What the details of a step that asks for no room
// said follows what it waits for, and is all they say once it is sent.
func (h *Handlers) waitForStorage(ctx context.Context, itemID, waits string, steps ...string) error {
	_, err := h.d.Store.Pool().Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending',
			attempts = GREATEST(attempts - CASE WHEN status = 'in_progress' THEN 1 ELSE 0 END, 0),
			startedat = NULL, finishedat = NULL, error = NULL, nextretryat = NULL, dispatchedat = NULL, modifiedat = now(),
			details = CASE WHEN step IN ('transcode', 'package') THEN $3::text
				WHEN starts_with(details, $3) THEN details ELSE concat_ws('; ', $3::text, details) END
		WHERE item_id = $1 AND step = ANY($2::text[]) AND status IN ('pending', 'in_progress')`, itemID, steps, waitsFor+waits)
	return err
}

// waitsNow is what a step that its worker reports as status waits for: what the
// worker says it waits for (pending, with what in the details), and its storage
// where the step failed while that was away, or shortly after; "" for any other
// report. The report counts neither an attempt nor a failure then.
func (h *Handlers) waitsNow(ctx context.Context, itemID, step, status string, details *string) (string, error) {
	paths := h.paths()
	if !paths.Set().Several() || step != "transcode" && step != "package" && !slices.Contains(readingSteps, step) {
		return "", nil
	}
	switch status {
	case processing.StatusPending:
		for _, waits := range []string{storage.WaitsNoRoom, storage.WaitsAway} {
			if details != nil && *details == waitsFor+waits {
				return waits, nil
			}
		}
	case processing.StatusFailed:
		if away, err := paths.AwayLately(ctx, h.d.Store.Pool(), itemID); err != nil || away {
			return storage.WaitsAway, err
		}
	}
	return "", nil
}

// extraWaitsNow is waitsNow of the step of the extra id, which it puts back
// (store.ExtraSentBack): whether it did, and the report counts nothing then.
func (h *Handlers) extraWaitsNow(ctx context.Context, id, step, status string) (bool, error) {
	if !h.d.Cfg.Storages.Several() || status != processing.StatusFailed && status != processing.StatusPending ||
		step != store.ExtraStepTranscode && step != store.ExtraStepPackage {
		return false, nil
	}
	x, _, err := h.liveExtra(ctx, id)
	if err != nil || x == nil {
		return false, err
	}
	if status == processing.StatusFailed {
		if away, err := h.paths().AwayLately(ctx, h.d.Store.Pool(), x.ItemID); err != nil || !away {
			return false, err
		}
	}
	return h.d.Store.ExtraSentBack(ctx, id, store.WaitsAskAgain)
}

// extraWaitsForRoom is waitsForRoom of an extra. One that waits for its
// transcoder is pending again and due later, one that waits for its packager is
// heard of now.
func (h *Handlers) extraWaitsForRoom(ctx context.Context, w http.ResponseWriter, x *model.Extra) bool {
	if h.d.Storages == nil || !h.d.Cfg.Storages.Several() || x.State == model.ExtraReady {
		return false
	}
	var bytes int64
	if x.SourceSize != nil {
		bytes = *x.SourceSize
	}
	encoded := x.State == model.ExtraTranscoded || x.State == model.ExtraPackaging
	waits, err := h.d.Storages.ExtraRoom(ctx, x.ItemID, x.ID, bytes, encoded)
	if err == nil && waits != "" {
		log.Printf("getAnalyzeExtra: %s is not handed out, it waits: %s", x.ID, waits)
		err = h.d.Store.ExtraWaits(ctx, x.ID, store.WaitsAskAgain)
	}
	if err != nil {
		log.Printf("getAnalyzeExtra: the room of %s: %v", x.ID, err)
		writeError(w, http.StatusInternalServerError, "extra lookup failed")
		return true
	}
	if waits == "" {
		return false
	}
	sayWaits(w, waits)
	return true
}

func sayWaits(w http.ResponseWriter, waits string) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "it waits for its storage: " + waits, "reason": waits})
}
