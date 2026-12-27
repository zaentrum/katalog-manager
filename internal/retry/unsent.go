package retry

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A series' reset sets its episodes' analyzer steps waiting, and their
// trigger goes as a retry's does. A step is noted as sent only once its event
// is: one a reset left unsent (no event bus, a process that died between the
// two) is sent by the sweep, and so are those of a reset older than the send.

// unsentAfter is how long a step waits unsent before the sweep sends it.
const unsentAfter = 6 * time.Hour

// SendReset sends the analyzer's waiting steps of the episodes ids that were
// never sent, which a series' reset left, and returns how many it sent. With
// no event bus, or without migration 033, it sends none.
func (s *Service) SendReset(ctx context.Context, ids []string) (int, error) {
	if len(ids) == 0 || s.unavailable(ctx) != "" {
		return 0, nil
	}
	return s.sendUnsent(ctx, ` AND s.item_id = ANY($2::text[])`, ids)
}

// sendLost sends the analyzer's steps that ran before (attempts), wait again
// and were never sent, for longer than unsentAfter, a batch of them. Only a
// reset leaves a step so: a step enqueued has run none, the analyzer reports
// none as waiting, and a claimed one is noted as sent.
func (s *Service) sendLost(ctx context.Context) (int, error) {
	return s.sendUnsent(ctx, ` AND s.attempts > 0 AND `+heard+` < localtimestamp - make_interval(secs => $2::float8)
		ORDER BY s.item_id, s.step LIMIT `+fmt.Sprint(batch), unsentAfter.Seconds())
}

// sendUnsent sends the trigger of the analyzer's waiting, never sent steps
// that which picks (its argument $2), of an episode that can run them: with a
// file of its own, which is no disc image, and its original. The steps are
// locked while their events go, so no other send takes them; the events that
// went are noted, and the steps of those that did not are put back failed, as
// a retry's are.
func (s *Service) sendUnsent(ctx context.Context, which string, arg any) (int, error) {
	// A caller that stops waiting leaves no event sent and not noted.
	ctx = context.WithoutCancel(ctx)
	gone := ""
	if s.withOriginal(ctx) != "" {
		gone = ` AND NOT ` + library.OriginalGone("s.item_id")
	}
	tx, err := s.st.Pool().Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `SELECT s.id, s.item_id, s.step, s.status, 'episode' FROM `+tbl+` s
		WHERE s.status = 'pending' AND s.dispatchedat IS NULL AND s.step = ANY($1::text[])
		  AND EXISTS (SELECT 1 FROM com_nalet_katalog_items i WHERE i.id = s.item_id AND i.type = 'episode'
			AND to_jsonb(i)->>'coveredby' IS NULL)
		  AND EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets p WHERE p.item_id = s.item_id AND p.isprimary = true)
		  AND NOT `+processing.DiscImageOf("s.item_id")+gone+which+`
		FOR UPDATE OF s SKIP LOCKED`, processing.AnalyzerSteps, arg)
	if err != nil {
		return 0, fmt.Errorf("find the steps never sent: %w", err)
	}
	var found []claimed
	for rows.Next() {
		var c claimed
		if err := rows.Scan(&c.id, &c.itemID, &c.step, &c.was, &c.itemType); err != nil {
			rows.Close()
			return 0, err
		}
		found = append(found, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	// The items' identities are read through the sweep's transaction, which
	// holds a connection of the pool, in a savepoint: what can't be read
	// leaves the transaction to note what went.
	sent, _, notSent, first := s.publish(ctx, found, asRetry, func(ctx context.Context, ids []string) (known map[string]store.Identity, err error) {
		err = pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
			known, err = store.IdentitiesOf(ctx, sp, ids)
			return err
		})
		return known, err
	})
	back := map[string]bool{}
	for _, c := range notSent {
		back[c.id] = true
	}
	var went []string
	for _, c := range found {
		if !back[c.id] {
			went = append(went, c.id)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE `+tbl+` SET dispatchedat = now(), modifiedat = now() WHERE id = ANY($1)`, went); err != nil {
		return 0, err
	}
	if err := s.putBack(ctx, tx, notSent, false, s.automatic(), asRetry, first); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	if first != nil {
		return sent, errors.New("some could not be sent: " + first.Error())
	}
	return sent, nil
}
