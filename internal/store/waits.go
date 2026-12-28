package store

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/model"
)

// WaitsFor starts the details of a step that say what its title waits for.
const WaitsFor = "waits_for="

// WaitsNotMounted starts the details of a step whose worker has no volume of the
// name that follows: waits_for=not-mounted:fast.
const WaitsNotMounted = WaitsFor + "not-mounted:"

var notMounted = regexp.MustCompile(`^` + WaitsNotMounted + `[a-z][a-z0-9-]{0,29}$`)

// SaysNotMounted is what a worker that reports a step with these details waits
// for, not-mounted:fast; "" where they say something else.
func SaysNotMounted(details string) string {
	if !notMounted.MatchString(details) {
		return ""
	}
	return strings.TrimPrefix(details, WaitsFor)
}

// WaitsAskAgain is how long after its worker asked last a step, or an extra,
// that waits for room or for its storage is sent again: a worker that waits
// asks more often than that, and is sent nothing beside.
const WaitsAskAgain = 10 * time.Minute

// ExtraWaits notes that the extra id waits for its storage: sent and not begun,
// it is pending and due again in again; encoded, it is heard of now. No failure
// is counted.
func (s *Store) ExtraWaits(ctx context.Context, id string, again time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+extrasTable+` SET
			state = CASE WHEN state = 'queued' THEN 'pending' ELSE state END,
			nextretryat = CASE WHEN state IN ('queued', 'pending') THEN now() + make_interval(secs => $2::float8) ELSE nextretryat END,
			dispatchedat = CASE WHEN state = 'transcoded' THEN now() WHEN state IN ('queued', 'pending') THEN NULL ELSE dispatchedat END,
			heartbeatat = CASE WHEN state IN ('transcoding', 'packaging') THEN now() ELSE heartbeatat END,
			modifiedat = now()
		WHERE id = $1 AND removedat IS NULL AND state IN ('pending', 'queued', 'transcoding', 'transcoded', 'packaging')`,
		id, again.Seconds())
	return noExtras(err)
}

// ExtraSentBack puts back the extra id, whose worker reported that its step can't
// run now, or a failure while its title's storage was away. No failure is counted.
// One that is not encoded yet is pending and due again in again, its attempt not
// counted; one that is encoded stays so, whichever worker reported, and is due to
// be announced to the packager again then (ClaimAnnouncedAgain). It answers the
// state it left the extra in, "" where the step is not what the extra is at.
func (s *Store) ExtraSentBack(ctx context.Context, id, step string, again time.Duration) (state string, err error) {
	at := []string{model.ExtraTranscoded, model.ExtraPackaging}
	if step == ExtraStepTranscode {
		at = []string{model.ExtraQueued, model.ExtraTranscoding, model.ExtraTranscoded}
	}
	err = s.pool.QueryRow(ctx, `UPDATE `+extrasTable+` SET
			state = CASE WHEN state IN ('transcoded', 'packaging') THEN 'transcoded' ELSE 'pending' END,
			attempts = GREATEST(attempts - CASE WHEN state = 'transcoding' THEN 1 ELSE 0 END, 0),
			nextretryat = now() + make_interval(secs => $2::float8), dispatchedat = NULL, heartbeatat = now(), modifiedat = now()
		WHERE id = $1 AND removedat IS NULL AND state = ANY($3::text[])
		RETURNING state`, id, again.Seconds(), at).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return state, noExtras(err)
}

// ClaimAnnouncedAgain claims the encoded extras that ExtraSentBack put back and
// that are due, of the extras x the condition of is true for, at most limit: each
// one's trigger is noted as sent now. Rows another caller claims are skipped.
func (s *Store) ClaimAnnouncedAgain(ctx context.Context, of string, limit int) ([]ClaimedExtra, error) {
	return claimedExtras(s.pool.Query(ctx, `WITH due AS (
			SELECT x.id FROM `+extrasTable+` x
			WHERE x.state = 'transcoded' AND x.removedat IS NULL AND x.nextretryat <= now()
			  AND EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.id = x.item_id) AND `+of+`
			ORDER BY x.nextretryat, x.id
			LIMIT $1
			FOR UPDATE SKIP LOCKED)
		UPDATE `+extrasTable+` x SET dispatchedat = now(), nextretryat = NULL, modifiedat = now()
		FROM due WHERE x.id = due.id
		RETURNING x.id, x.item_id, x.kind, x.registeredby, x.failures`, limit))
}

// AnnounceLater has the extras of ids that ClaimAnnouncedAgain claimed, and whose
// trigger could not be sent, be due again in again.
func (s *Store) AnnounceLater(ctx context.Context, ids []string, again time.Duration) error {
	_, err := s.pool.Exec(ctx, `UPDATE `+extrasTable+` SET dispatchedat = NULL,
			nextretryat = now() + make_interval(secs => $2::float8), modifiedat = now()
		WHERE id = ANY($1) AND state = 'transcoded' AND dispatchedat IS NOT NULL`, ids, again.Seconds())
	return noExtras(err)
}

// OnlySaysAWaitSQL is true of the processing step s (a name of the table in
// the query around it) that is a package step made only to say that its title
// waits for a subtitle file. It is made without a time of change, and every
// writer that takes it over sets one.
func OnlySaysAWaitSQL(s string) string {
	return "(" + s + ".step = 'package' AND " + s + ".modifiedat IS NULL AND starts_with(COALESCE(" + s + ".details, ''), '" + WaitsFor + "'))"
}
