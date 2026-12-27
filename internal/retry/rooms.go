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

// sendWaiting sends the steps that waited for room and have it now, the one
// that waits longest first, and returns how many.
func (s *Service) sendWaiting(ctx context.Context) (int, error) {
	if s.rooms == nil {
		return 0, nil
	}
	rows, err := s.st.Pool().Query(ctx, `SELECT s.id, s.item_id, s.step FROM `+tbl+` s
		WHERE s.status = 'pending' AND s.dispatchedat IS NULL AND s.step IN ('transcode', 'package') AND s.details = ANY($1::text[])
		  AND `+heard+` < localtimestamp - make_interval(secs => $2::float8)
		ORDER BY s.createdat, s.item_id, s.step`, roomWaits, store.WaitsAskAgain.Seconds())
	if err != nil {
		return 0, err
	}
	var waiting []claimed
	for rows.Next() {
		var c claimed
		if err := rows.Scan(&c.id, &c.itemID, &c.step); err != nil {
			rows.Close()
			return 0, err
		}
		waiting = append(waiting, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	sent := 0
	for _, c := range waiting {
		if away, err := s.rooms.Waiting(ctx, c.itemID); err != nil {
			return sent, err
		} else if away {
			continue
		}
		step, waits, err := s.rooms.StepRoom(ctx, c.itemID)
		if err != nil {
			return sent, err
		}
		if waits != "" || step != c.step {
			continue
		}
		ready, err := s.claim(ctx, `UPDATE `+tbl+` s SET dispatchedat = now(), modifiedat = now(), details = NULL
			WHERE s.id = $1 AND s.status = 'pending' AND s.dispatchedat IS NULL AND s.details = ANY($2::text[])`+
			s.withOriginal(ctx)+notDiscImage+` RETURNING `+claimedColumns, c.id, roomWaits)
		if err != nil {
			return sent, err
		}
		n, _, notSent, _ := s.dispatch(ctx, ready, true, asReencode)
		if sent += n; len(notSent) > 0 {
			return sent, nil
		}
		if n > 0 {
			log.Printf("retry: the %s of %s has its room now, and is sent", c.step, c.itemID)
		}
	}
	return sent, nil
}
