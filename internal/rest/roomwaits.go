package rest

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"slices"

	"github.com/zaentrum/katalog-manager/internal/library"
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
// whether it answered, and the step it found the title's next, "" where it named
// none.
func (h *Handlers) waitsForRoom(ctx context.Context, w http.ResponseWriter, itemID string) (step string, answered bool) {
	if h.d.Storages == nil || !h.d.Cfg.Storages.Several() {
		return "", false
	}
	step, waits, err := h.d.Storages.StepRoom(ctx, itemID)
	if err == nil && waits != "" {
		log.Printf("getAnalyzeItem: %s is not handed out, its %s waits: %s", itemID, step, waits)
		err = h.keepWait(ctx, itemID, step, waits)
	} else if err == nil && step != "" {
		_, err = h.d.Store.Pool().Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = NULL
			WHERE item_id = $1 AND step = $2 AND details = ANY($3::text[])`, itemID, step,
			[]string{waitsFor + storage.WaitsNoRoom, waitsFor + storage.WaitsAway})
	}
	if err != nil {
		log.Printf("getAnalyzeItem: the room of %s: %v", itemID, err)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return step, true
	}
	if waits == "" {
		return step, false
	}
	sayWaits(w, waits)
	return step, true
}

// keepWait keeps that the title, whose record is refused, waits for waits: on
// its next step where StepRoom named one, else as waitForAnalysis does.
func (h *Handlers) keepWait(ctx context.Context, itemID, step, waits string) error {
	if step != "" {
		return h.stepWaits(ctx, itemID, step, waitsFor+waits)
	}
	return h.waitForAnalysis(ctx, itemID, waits, readingSteps)
}

// keepsLibraryAway is keepWait where err, from reading the title's library after
// waitsForRoom found its storage there, says that the storage has gone since. It
// asks no storage. With one storage, and for any other error, it keeps nothing.
func (h *Handlers) keepsLibraryAway(ctx context.Context, itemID, step string, err error) error {
	var refused *storage.Refused
	gone := errors.As(err, &refused) && refused.Code == storage.RefusedAway || library.StorageAway(err) != nil
	if !gone || !h.d.Cfg.Storages.Several() {
		return nil
	}
	return h.keepWait(ctx, itemID, step, storage.WaitsAway)
}

// stepWaits says on the item's step what it waits for: it is pending, also one a
// worker began, as that one is given no folder and does nothing, and its start
// counts no attempt; it is not sent any more, and heard of now, so that nobody
// takes it for silent. A step there is not yet is made, waiting.
func (h *Handlers) stepWaits(ctx context.Context, itemID, step, details string) error {
	_, err := h.d.Store.Pool().Exec(ctx, insertWaiting+`
		ON CONFLICT (item_id, step) DO UPDATE SET status = 'pending', startedat = NULL, details = excluded.details,
				attempts = GREATEST(t.attempts - CASE WHEN t.status = 'in_progress' THEN 1 ELSE 0 END, 0), modifiedat = now(), dispatchedat = NULL
			WHERE t.status IN ('pending', 'in_progress')`, itemID, step, details)
	return err
}

// insertWaiting makes the step $2 of the item $1 waiting, its details $3. The
// item's row is held, so that no step is made for a title being removed.
const insertWaiting = `INSERT INTO com_nalet_katalog_itemprocessingsteps AS t
		(id, createdat, modifiedat, item_id, step, status, attempts, details)
	SELECT gen_random_uuid()::varchar, now(), now(), i.id, $2::text, 'pending', 0, $3::text
	FROM (SELECT id, type FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE) i`

// readingSteps are the steps that ask for no room: they read the title's
// original, and move it.
var readingSteps = append(slices.Clone(processing.AnalyzerSteps), processing.StepTakeIn)

// pipelineSteps are those of the analysis and of what follows it.
var pipelineSteps = append(slices.Clone(readingSteps), "transcode", "package")

// reportedStepWaits is waitForStorage of the step a worker reports, which is
// made, waiting, where there is none yet: a title just handed over has no step
// of the analysis before its worker reports one. A step that is done, failed or
// skipped stays. The take-in's is not made: katalog-manager makes it as it
// sends it.
func (h *Handlers) reportedStepWaits(ctx context.Context, itemID, step, waits string) error {
	if err := h.waitForStorage(ctx, itemID, waits, step); err != nil || step == processing.StepTakeIn {
		return err
	}
	_, err := h.d.Store.Pool().Exec(ctx, insertWaiting+`
		ON CONFLICT (item_id, step) DO NOTHING`, itemID, step, waitsFor+waits)
	return err
}

// waitForAnalysis is waitForStorage of steps, for what names no step: the read
// of a title's record, and the analyzer giving up on it. A movie or episode
// with no step of the analysis, nor of what follows it, as one just handed
// over, gets one that waits: that is all the sweep needs to send it to the
// analyzer (retry), which runs every pass that has no answer. A title with such
// a step gets none, as it would be analysed anew.
func (h *Handlers) waitForAnalysis(ctx context.Context, itemID, waits string, steps []string) error {
	if err := h.waitForStorage(ctx, itemID, waits, steps...); err != nil {
		return err
	}
	_, err := h.d.Store.Pool().Exec(ctx, insertWaiting+`
		WHERE lower(i.type) IN ('movie', 'episode') AND NOT EXISTS (
			SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s WHERE s.item_id = i.id AND s.step = ANY($4::text[]))
		ON CONFLICT (item_id, step) DO NOTHING`, itemID, processing.EveryAnalysisSteps[0], waitsFor+waits, pipelineSteps)
	return err
}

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
	if step != "transcode" && step != "package" && !slices.Contains(readingSteps, step) {
		return "", nil
	}
	// The volume a worker lacks may be a library's folder, also with one storage.
	if status == processing.StatusPending && details != nil {
		if waits := store.SaysNotMounted(*details); waits != "" {
			return waits, nil
		}
	}
	if !paths.Set().Several() {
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
// (store.ExtraSentBack): the state it is in then, and the report counts nothing;
// "" for any other report.
func (h *Handlers) extraWaitsNow(ctx context.Context, id, step, status string, details json.RawMessage) (string, error) {
	var said string
	_ = json.Unmarshal(details, &said) // details may be anything: only a text says a wait
	lacks := status == processing.StatusPending && store.SaysNotMounted(said) != ""
	if !h.d.Cfg.Storages.Several() && !lacks || status != processing.StatusFailed && status != processing.StatusPending ||
		step != store.ExtraStepTranscode && step != store.ExtraStepPackage {
		return "", nil
	}
	x, _, err := h.liveExtra(ctx, id)
	if err != nil || x == nil {
		return "", err
	}
	if status == processing.StatusFailed {
		if away, err := h.paths().AwayLately(ctx, h.d.Store.Pool(), x.ItemID); err != nil || !away {
			return "", err
		}
	}
	return h.d.Store.ExtraSentBack(ctx, id, step, store.WaitsAskAgain)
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
