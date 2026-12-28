package rest

import (
	"context"
	"path/filepath"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What the details of a step that waits for a title's subtitle files say: what
// it waits for, and the file, last as a name may hold spaces; the source's
// record where that is what cannot be read.
const (
	waitsFor        = store.WaitsFor
	waitsStorage    = "storage"
	waitsPermission = "permission"
)

// sayWaiting says on the step the packager is kept waiting in that it waits,
// and for which file: on a take-in that is enqueued or at work, otherwise on the
// package's. A package step is made, as pending, once the transcode has ended
// and nothing took the title in. A step that ended or failed keeps what it
// says, and the step's times are left to its worker.
func (h *Handlers) sayWaiting(ctx context.Context, itemID string, away *outOfReach) error {
	reason := waitsStorage
	if away.status() != 503 {
		reason = waitsPermission
	}
	attribute := " record="
	if subtitleFileSuffixes[strings.ToLower(filepath.Ext(away.path))] {
		attribute = " subtitle_file="
	}
	details := waitsFor + reason + attribute + filepath.Base(away.path)
	tag, err := h.d.Store.Pool().Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps s SET details = $2
		WHERE s.item_id = $1 AND s.status IN ('pending', 'in_progress') AND s.step = CASE WHEN EXISTS (
			SELECT 1 FROM com_nalet_katalog_itemprocessingsteps t
			WHERE t.item_id = $1 AND t.step = 'takein' AND t.status IN ('pending', 'in_progress')) THEN 'takein' ELSE 'package' END`,
		itemID, details)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	// The step made here has no time of change, which tells it from a step of
	// the pipeline (store.OnlySaysAWaitSQL). The item is held as the other
	// writers of steps hold it: a removal that has it is waited for.
	_, err = h.d.Store.Pool().Exec(ctx, `INSERT INTO com_nalet_katalog_itemprocessingsteps
			(id, createdat, modifiedat, item_id, step, status, attempts, details)
		SELECT gen_random_uuid()::varchar, now(), NULL, i.id, 'package', 'pending', 0, $2::text
		FROM (SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR KEY SHARE) i
		JOIN com_nalet_katalog_itemprocessingsteps s ON s.item_id = i.id
		WHERE s.step = 'transcode' AND s.status IN ('done', 'skipped', 'not_applicable')
			AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps t WHERE t.item_id = $1 AND t.step = 'takein')
		ON CONFLICT (item_id, step) DO NOTHING`, itemID, details)
	return err
}

// saidNoMore takes from the item's steps that they wait for a subtitle file,
// its record having been told: a step made only to say so goes, any other
// stays.
func (h *Handlers) saidNoMore(ctx context.Context, itemID string) error {
	if _, err := h.d.Store.Pool().Exec(ctx, `DELETE FROM com_nalet_katalog_itemprocessingsteps s
		WHERE s.item_id = $1 AND `+store.OnlySaysAWaitSQL("s"), itemID); err != nil {
		return err
	}
	_, err := h.d.Store.Pool().Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = NULL
		WHERE item_id = $1 AND step IN ('package', 'takein') AND starts_with(details, $2) AND NOT starts_with(details, $3)
			AND NOT starts_with(details, $4)`,
		// one that waits for its storage, or for a worker that has its volume, is sent by what it says
		itemID, waitsFor, waitsFor+storage.WaitsAway, store.WaitsNotMounted)
	return err
}
