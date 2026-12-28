package retry

import (
	"context"
	"log"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title's transcode or package whose storage has no room for it, or is away,
// waits: it is pending, unsent, and its details say why (rest.waitsForRoom). No
// attempt is counted. It is sent again once the room is there and its worker
// asks no more.
//
// On each storage the oldest goes first: while it has no room, no younger one
// is sent, however little that needs, as it would never get its room
// otherwise. A step that asks for the first time waits behind those that wait
// (store.WaitsBehind).

// Rooms asks for the room of a title's next step (storageops.Service): the step
// and what it waits for, "" where the room is there. Waiting reports whether
// the storage of a title is one that is away, asking none.
type Rooms interface {
	StepRoom(ctx context.Context, itemID string) (step, waits string, err error)
	Waiting(ctx context.Context, itemID string) (bool, error)
}

// WithRooms has the sweep send the steps that waited for room again.
func (s *Service) WithRooms(r Rooms) *Service {
	s.rooms = r
	return s
}

// roomWaits are the details of a step that waits for room, or its storage.
var roomWaits = []string{store.WaitsFor + storage.WaitsNoRoom, store.WaitsFor + storage.WaitsAway}

// waiting is a step that waits for room, and the storage it waits for. One that
// is not due yet asks by itself, and is sent nothing.
type waiting struct {
	claimed
	storage string
	due     bool
}

// sendWaiting sends the steps that waited for room and have it now, of each
// storage the one that waits longest first and none after the first that has to
// wait on, and returns how many.
func (s *Service) sendWaiting(ctx context.Context) (int, error) {
	if s.rooms == nil {
		return 0, nil
	}
	all, err := s.waitingForRoom(ctx)
	if err != nil {
		return 0, err
	}
	sent, stop := 0, map[string]bool{}
	for _, c := range all {
		if stop[c.storage] {
			continue
		}
		if !c.due {
			stop[c.storage] = true
			continue
		}
		if away, err := s.rooms.Waiting(ctx, c.itemID); err != nil {
			return sent, err
		} else if away {
			stop[c.storage] = true
			continue
		}
		step, waits, err := s.rooms.StepRoom(ctx, c.itemID)
		if err != nil {
			return sent, err
		}
		if waits != "" {
			stop[c.storage] = true
			continue
		}
		var ready []claimed
		if step == c.step {
			if ready, err = s.claim(ctx, `UPDATE `+tbl+` s SET dispatchedat = now(), modifiedat = now(), details = NULL
				WHERE s.id = $1 AND s.status = 'pending' AND s.dispatchedat IS NULL AND s.details = ANY($2::text[])`+
				s.withOriginal(ctx)+notDiscImage+` RETURNING `+claimedColumns, c.id, roomWaits); err != nil {
				return sent, err
			}
		}
		if len(ready) == 0 {
			// Another step of the title comes first, or this one can't be sent. It
			// does not wait for room: nothing waits behind it, and one that can't be
			// sent keeps none.
			tag, err := s.st.Pool().Exec(ctx, `UPDATE `+tbl+` SET details = NULL
				WHERE id = $1 AND status = 'pending' AND dispatchedat IS NULL AND details = ANY($2::text[])`, c.id, roomWaits)
			if err == nil && step == c.step && tag.RowsAffected() > 0 {
				err = store.PlaceOver(ctx, s.st.Pool(), c.itemID, "")
			}
			if err != nil {
				return sent, err
			}
			continue
		}
		n, _, notSent, _ := s.dispatch(ctx, ready, true, asReencode)
		if sent += n; len(notSent) > 0 {
			return sent, nil
		}
		log.Printf("retry: the %s of %s has its room now, and is sent", c.step, c.itemID)
	}
	return sent, nil
}

// waitingForRoom are the steps that wait for room, the oldest first.
func (s *Service) waitingForRoom(ctx context.Context) ([]waiting, error) {
	rows, err := s.st.Pool().Query(ctx, `SELECT s.id, s.item_id, s.step, COALESCE(`+store.StorageIDSQL("i")+`, ''),
			`+heard+` < localtimestamp - make_interval(secs => $2::float8)
		FROM `+tbl+` s LEFT JOIN com_nalet_katalog_items i ON i.id = s.item_id
		WHERE s.status = 'pending' AND s.dispatchedat IS NULL AND s.step IN ('transcode', 'package') AND s.details = ANY($1::text[])
		ORDER BY s.createdat, s.item_id, s.step`, roomWaits, store.WaitsAskAgain.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []waiting
	for rows.Next() {
		var c waiting
		if err := rows.Scan(&c.id, &c.itemID, &c.step, &c.storage, &c.due); err != nil {
			return nil, err
		}
		all = append(all, c)
	}
	return all, rows.Err()
}
