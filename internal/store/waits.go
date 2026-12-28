package store

import (
	"context"
	"time"
)

// WaitsFor starts the details of a step that say what its title waits for.
const WaitsFor = "waits_for="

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

// ExtraSentBack puts back the extra id, whose worker reported a failure while
// its title's storage was away: it is pending and due again in again, its
// attempt not counted, nor a failure. It reports whether it did: one that is at
// no worker is left.
func (s *Store) ExtraSentBack(ctx context.Context, id string, again time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE `+extrasTable+` SET state = 'pending',
			attempts = GREATEST(attempts - CASE WHEN state IN ('transcoding', 'packaging') THEN 1 ELSE 0 END, 0),
			nextretryat = now() + make_interval(secs => $2::float8), dispatchedat = NULL, heartbeatat = now(), modifiedat = now()
		WHERE id = $1 AND removedat IS NULL AND state IN ('queued', 'transcoding', 'transcoded', 'packaging')`,
		id, again.Seconds())
	return tag.RowsAffected() > 0, noExtras(err)
}

// OnlySaysAWaitSQL is true of the processing step s (a name of the table in
// the query around it) that is a package step made only to say that its title
// waits for a subtitle file. It is made without a time of change, and every
// writer that takes it over sets one.
func OnlySaysAWaitSQL(s string) string {
	return "(" + s + ".step = 'package' AND " + s + ".modifiedat IS NULL AND starts_with(COALESCE(" + s + ".details, ''), '" + WaitsFor + "'))"
}
