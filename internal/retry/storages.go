package retry

import (
	"context"
	"log"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A title on a storage that is away is sent to no worker, and none of its steps
// counts as failed for its worker's silence, not until its storage has been back
// for a while: they wait as they are. A step a worker was not given then, or
// reported failed, waits with waitsAway (rest.waitForStorage), its attempt taken
// back, and is sent again once the storage is there.

// waitsAway starts the details of a step that waits for its storage. What an
// analysis step's or a take-in's said before follows it.
const waitsAway = store.WaitsFor + storage.WaitsAway

// In has the sweep ask the storages of the library of cfg.
func (s *Service) In(cfg config.Config) *Service {
	s.paths = library.PathsOf(cfg)
	return s
}

// sendBack sends the analysis steps and the take-ins that waited for their
// storage and have it now, a batch of them, and returns how many. The
// transcodes and the packages ask for their room besides (sendWaiting).
func (s *Service) sendBack(ctx context.Context) (int, error) {
	if !s.paths.Set().Several() {
		return 0, nil
	}
	rows, err := s.claim(ctx, `WITH back AS (
			SELECT s.id FROM `+tbl+` s
			WHERE s.status = 'pending' AND s.dispatchedat IS NULL AND s.step NOT IN ('transcode', 'package')
			  AND s.step = ANY($2::text[]) AND starts_with(s.details, $3)
			  AND `+heard+` < localtimestamp - make_interval(secs => $4::float8)
			  AND `+s.paths.TitleThere(ctx, "s.item_id")+s.withOriginal(ctx)+notDiscImage+`
			ORDER BY s.modifiedat, s.id
			LIMIT $1
			FOR UPDATE SKIP LOCKED)
		UPDATE `+tbl+` s SET dispatchedat = now(), modifiedat = now(), details = NULLIF(substr(s.details, length($3) + 3), '')
		FROM back WHERE s.id = back.id
		RETURNING `+claimedColumns, batch, triggered, waitsAway, store.WaitsAskAgain.Seconds())
	if err != nil {
		return 0, err
	}
	var takeIns, analyses []claimed
	for _, c := range rows {
		if c.step == processing.StepTakeIn {
			takeIns = append(takeIns, c)
		} else {
			analyses = append(analyses, c)
		}
	}
	taken, _, _, _ := s.dispatch(ctx, takeIns, true, asTakeIn)
	sent, _, _, _ := s.dispatch(ctx, analyses, true, asReplaced)
	if sent += taken; sent > 0 {
		log.Printf("retry: %d steps waited for their storage, which is back, and are sent", sent)
	}
	return sent, nil
}
