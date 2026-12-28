package rest

import (
	"context"
	"log"
	"net/http"

	"github.com/zaentrum/katalog-manager/internal/model"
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
		err = h.stepWaits(ctx, itemID, step, waitsFor+waits)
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
