package rest

import (
	"context"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

var segmentKinds = map[string]bool{"intro": true, "recap": true, "credits": true, "preview": true}

var segmentSources = map[string]bool{
	"tidb": true, "chapter": true, "subtitle": true, "silence": true, "blackframe": true,
	"chromaprint": true, "whisper": true, "transnet": true, "manual": true,
}

const segmentKindsMsg = "kind must be one of [intro, recap, credits, preview]"
const segmentSourcesMsg = "source must be one of [tidb, chapter, subtitle, silence, blackframe, chromaprint, whisper, transnet, manual]"

// sourceManual is the source of a mark set by hand.
const sourceManual = "manual"

// segRow is a mark of a PUT.
type segRow struct {
	kind, source string
	start, end   int64
	conf         *float64
	label        *string
}

// handSetKinds are, in tx, the kinds of the item's marks set by hand.
func handSetKinds(ctx context.Context, tx pgx.Tx, itemID string) (map[string]bool, error) {
	rows, err := tx.Query(ctx, `SELECT DISTINCT kind FROM com_nalet_katalog_mediasegments
		WHERE item_id = $1 AND source = $2`, itemID, sourceManual)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	kinds := map[string]bool{}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		kinds[k] = true
	}
	return kinds, rows.Err()
}

// putSegments ports SegmentsController#replaceForItem: atomic DELETE + batch
// INSERT of TIDB-aligned segments, keeping the marks set by hand when the
// workers' service account sends a set that holds none, and writing none of a
// kind removed by hand (putRemovedMark), and none looked up by another match
// than the title has ("matchRevision", ofItsMatch): the answer counts those as
// "ofAnotherMatch", and where the worker named the revision its step tidb waits
// to be run again. Validates
// 0 <= start < end; touches no other processing step. 404 unknown item, 400 on
// validation failure.
func (h *Handlers) putSegments(w http.ResponseWriter, r *http.Request) {
	itemID := chi.URLParam(r, "itemId")
	ctx := reqCtx(r)

	ok, err := itemExists(ctx, h.d.Store.Pool(), itemID)
	if err != nil {
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "unknown item: "+itemID)
		return
	}

	var body map[string]any
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "missing 'segments' array")
		return
	}
	raw, present := body["segments"]
	list, isList := raw.([]any)
	if !present || !isList {
		writeError(w, http.StatusBadRequest, "missing 'segments' array")
		return
	}

	rows := make([]segRow, 0, len(list))
	for _, o := range list {
		seg, isMap := o.(map[string]any)
		if !isMap {
			writeError(w, http.StatusBadRequest, "segment entries must be objects")
			return
		}
		kindP := asString(seg["kind"])
		sourceP := asString(seg["source"])
		start, startOK := asLong(seg["startMs"])
		end, endOK := asLong(seg["endMs"])
		var conf *float64
		if c, ok := asDouble(seg["confidence"]); ok {
			conf = &c
		}
		label := asString(seg["label"])

		if kindP == nil || !segmentKinds[*kindP] {
			writeError(w, http.StatusBadRequest, segmentKindsMsg)
			return
		}
		if sourceP == nil || !segmentSources[*sourceP] {
			writeError(w, http.StatusBadRequest, segmentSourcesMsg)
			return
		}
		if !startOK || !endOK || end <= start || start < 0 {
			writeError(w, http.StatusBadRequest, "startMs/endMs invalid (need 0 <= start < end)")
			return
		}
		rows = append(rows, segRow{kind: *kindP, source: *sourceP, start: start, end: end, conf: conf, label: label})
	}

	pool := h.d.Store.Pool()
	tx, err := pool.Begin(ctx)
	if err != nil {
		http.Error(w, "segments tx failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback(ctx)

	// A mark set by hand (source manual) is no analyzer's to replace: a set
	// the workers' service account sends that holds none keeps the title's,
	// and nothing else of their kinds is written. A set that holds one is the
	// whole set, as is every set an admin sends, who so removes the last one.
	if found, err := store.LockMarks(ctx, tx, itemID); err != nil {
		http.Error(w, "segments lookup failed", http.StatusInternalServerError)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, "unknown item: "+itemID)
		return
	}
	del := `DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1`
	caller, _ := auth.PrincipalFrom(ctx)
	service := h.d.Cfg.Policy().IsService(caller)

	// Of a kind removed by hand nothing is written, until a mark an admin
	// sets by hand takes the record's place.
	removed, _, err := store.RemovedMarkKinds(ctx, tx, itemID)
	if err != nil {
		http.Error(w, "segments lookup failed", http.StatusInternalServerError)
		return
	}
	if !service {
		for _, s := range rows {
			if s.source != sourceManual || !removed[s.kind] {
				continue
			}
			if _, err := tx.Exec(ctx, `DELETE FROM `+store.RemovedMarksTable+` WHERE item_id = $1 AND kind = $2`,
				itemID, s.kind); err != nil {
				http.Error(w, "segments delete failed", http.StatusInternalServerError)
				return
			}
			delete(removed, s.kind)
		}
	}
	rows = slices.DeleteFunc(rows, func(s segRow) bool { return removed[s.kind] })
	refused := 0
	if service && slices.ContainsFunc(rows, ofLookup) {
		var read *int64
		if n, ok := asLong(body["matchRevision"]); ok {
			read = &n
		}
		ok, err := h.ofItsMatch(ctx, tx, itemID, read)
		if err != nil {
			http.Error(w, "segments lookup failed", http.StatusInternalServerError)
			return
		}
		if !ok {
			all := len(rows)
			rows = slices.DeleteFunc(rows, ofLookup)
			refused = all - len(rows)
			if read != nil {
				// The match it has now is looked up yet.
				if err := library.LookMarksUp(ctx, tx, h.d.Steps.Legacy(), itemID); err != nil {
					http.Error(w, "segments step failed", http.StatusInternalServerError)
					return
				}
			}
		}
	}
	if service &&
		!slices.ContainsFunc(rows, func(s segRow) bool { return s.source == sourceManual }) {
		kept, err := handSetKinds(ctx, tx, itemID)
		if err != nil {
			http.Error(w, "segments lookup failed", http.StatusInternalServerError)
			return
		}
		rows = slices.DeleteFunc(rows, func(s segRow) bool { return kept[s.kind] })
		del += ` AND source IS DISTINCT FROM '` + sourceManual + `'`
	}
	if _, err := tx.Exec(ctx, del, itemID); err != nil {
		http.Error(w, "segments delete failed", http.StatusInternalServerError)
		return
	}
	if len(rows) > 0 {
		batch := &pgx.Batch{}
		for _, s := range rows {
			batch.Queue(`INSERT INTO com_nalet_katalog_mediasegments
				(id, createdat, modifiedat, item_id, kind, startms, endms, source, confidence, label)
				VALUES (gen_random_uuid()::varchar, now(), now(), $1, $2, $3, $4, $5, $6, $7)`,
				itemID, s.kind, s.start, s.end, s.source, s.conf, s.label)
		}
		br := tx.SendBatch(ctx, batch)
		for range rows {
			if _, err := br.Exec(); err != nil {
				br.Close()
				http.Error(w, "segments insert failed", http.StatusInternalServerError)
				return
			}
		}
		if err := br.Close(); err != nil {
			http.Error(w, "segments insert failed", http.StatusInternalServerError)
			return
		}
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, "segments commit failed", http.StatusInternalServerError)
		return
	}
	answer := map[string]any{"itemId": itemID, "written": len(rows)}
	if refused > 0 {
		answer["ofAnotherMatch"] = refused
	}
	writeJSON(w, http.StatusOK, answer)
}

// ofLookup reports whether a mark was looked up by the title's match.
func ofLookup(s segRow) bool { return s.source == "tidb" }

// ofItsMatch reports whether marks looked up for the item, whose row tx holds,
// are of the match it has: read is the revision the worker looked them up under
// (matchRevision of its item's record), nil from a worker that names none, whose
// step then has to have begun after the match was made.
func (h *Handlers) ofItsMatch(ctx context.Context, tx pgx.Tx, itemID string, read *int64) (bool, error) {
	revision, at, err := h.d.Store.MatchLookedUpBy(ctx, tx, itemID)
	if err != nil {
		return false, err
	}
	if read != nil {
		return revision != nil && int64(*revision) == *read, nil
	}
	if revision == nil || at == nil {
		return true, nil
	}
	var before bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 AND step = 'tidb' AND (startedat::timestamptz < $2 OR status = 'pending' AND details = $3))`,
		itemID, *at, processing.NewMatchNote).Scan(&before)
	return !before, err
}

// lookedUpAgain takes the end of the step tidb that a worker reports with the
// revision read of the match it looked up, where the title has another by now:
// what it found, or that it found nothing, is not the title's, and the step waits
// to be run again. One that waits already is left. again false: the report is of
// the match the title has, and nothing is written.
func (h *Handlers) lookedUpAgain(ctx context.Context, itemID, status string, read int64) (again bool, err error) {
	err = h.d.Steps.InTx(ctx, func(tx pgx.Tx) error {
		again = false
		if found, err := store.LockMarks(ctx, tx, itemID); err != nil || !found {
			return err // of no title: the report says so
		}
		if ok, err := h.ofItsMatch(ctx, tx, itemID, &read); err != nil || ok {
			return err
		}
		again = true
		var waits bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
			WHERE item_id = $1 AND step = 'tidb' AND status = 'pending')`, itemID).Scan(&waits); err != nil || waits {
			return err
		}
		if err := h.d.Steps.ReportIn(ctx, tx, itemID, "tidb", processing.Report{Status: status, NoEnd: true}); err != nil {
			return err
		}
		return library.LookMarksUp(ctx, tx, h.d.Steps.Legacy(), itemID)
	})
	return again, err
}

// putRemovedMark serves PUT /api/segments/items/{itemId}/byhand/{kind}: an
// admin says that the title has no mark of the kind. Its marks of the kind go,
// and no writer adds one while the record is there.
func (h *Handlers) putRemovedMark(w http.ResponseWriter, r *http.Request) {
	h.setByHand(w, r, true)
}

// deleteByHand serves DELETE /api/segments/items/{itemId}/byhand/{kind}: what
// was set by hand of the kind, the record that there is none or the marks of
// source manual, is given up. The next analysis writes the kind again.
func (h *Handlers) deleteByHand(w http.ResponseWriter, r *http.Request) {
	h.setByHand(w, r, false)
}

func (h *Handlers) setByHand(w http.ResponseWriter, r *http.Request, none bool) {
	itemID, kind := chi.URLParam(r, "itemId"), chi.URLParam(r, "kind")
	ctx := reqCtx(r)
	if !segmentKinds[kind] {
		writeError(w, http.StatusBadRequest, segmentKindsMsg)
		return
	}
	ok, err := itemExists(ctx, h.d.Store.Pool(), itemID)
	if err != nil {
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, "unknown item: "+itemID)
		return
	}
	tx, err := h.d.Store.Pool().Begin(ctx)
	if err != nil {
		http.Error(w, "segments tx failed", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback(ctx)
	if found, err := store.LockMarks(ctx, tx, itemID); err != nil {
		http.Error(w, "segments lookup failed", http.StatusInternalServerError)
		return
	} else if !found {
		writeError(w, http.StatusNotFound, "unknown item: "+itemID)
		return
	}
	_, ready, err := store.RemovedMarkKinds(ctx, tx, itemID)
	if err != nil {
		http.Error(w, "segments lookup failed", http.StatusInternalServerError)
		return
	}
	if !ready {
		writeError(w, http.StatusServiceUnavailable, "migration db/migrations/086_removed_marks.sql is not in place")
		return
	}
	del := `DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1 AND kind = $2`
	record := `INSERT INTO ` + store.RemovedMarksTable + ` (item_id, kind) VALUES ($1, $2) ON CONFLICT DO NOTHING`
	if !none {
		del += ` AND source = '` + sourceManual + `'`
		record = `DELETE FROM ` + store.RemovedMarksTable + ` WHERE item_id = $1 AND kind = $2`
	}
	tag, err := tx.Exec(ctx, del, itemID, kind)
	if err != nil {
		http.Error(w, "segments delete failed", http.StatusInternalServerError)
		return
	}
	if _, err := tx.Exec(ctx, record, itemID, kind); err != nil {
		http.Error(w, "segments record failed", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		http.Error(w, "segments commit failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"itemId": itemID, "kind": kind, "removed": tag.RowsAffected()})
}

// deleteSegments ports SegmentsController#deleteForItem (no 404 check).
func (h *Handlers) deleteSegments(w http.ResponseWriter, r *http.Request) {
	itemID := chi.URLParam(r, "itemId")
	tag, err := h.d.Store.Pool().Exec(reqCtx(r),
		`DELETE FROM com_nalet_katalog_mediasegments WHERE item_id = $1`, itemID)
	if err != nil {
		http.Error(w, "segments delete failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"itemId": itemID, "removed": tag.RowsAffected()})
}

// itemExists reproduces the COUNT(*) existence check the controllers do.
func itemExists(ctx context.Context, pool *pgxpool.Pool, itemID string) (bool, error) {
	var n int
	err := pool.QueryRow(ctx,
		`SELECT COUNT(*) FROM com_nalet_katalog_items WHERE id = $1`, itemID).Scan(&n)
	if err != nil {
		return false, err
	}
	return n > 0, nil
}
