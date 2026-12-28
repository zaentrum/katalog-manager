package retry

import (
	"context"
	"log"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A step whose worker has not mounted the volume of its title waits: it is
// pending, unsent, and its details name the volume (waits_for=not-mounted:fast,
// rest.waitsNow). No attempt is counted, and nothing is said of the title. It is
// sent again store.WaitsAskAgain after it was heard of last, as often as it
// takes: whether its worker has the volume now only that worker knows. A title
// that has no room, or whose storage is away, waits for that when its record is
// asked for.

// sendUnmounted sends the steps that wait so and are due, a batch of them, and
// returns how many.
func (s *Service) sendUnmounted(ctx context.Context) (int, error) {
	rows, err := s.claim(ctx, `WITH due AS (
			SELECT s.id FROM `+tbl+` s
			WHERE s.status = 'pending' AND s.dispatchedat IS NULL AND s.step = ANY($2::text[]) AND starts_with(s.details, $3)
			  AND `+heard+` < localtimestamp - make_interval(secs => $4::float8)
			  AND `+s.paths.TitleThere(ctx, "s.item_id")+s.withOriginal(ctx)+notDiscImage+`
			ORDER BY s.modifiedat, s.id
			LIMIT $1
			FOR UPDATE SKIP LOCKED)
		UPDATE `+tbl+` s SET dispatchedat = now(), modifiedat = now(),
			details = NULLIF(regexp_replace(s.details, '^[^;]*(; )?', ''), '')
		FROM due WHERE s.id = due.id
		RETURNING `+claimedColumns, batch, triggered, store.WaitsNotMounted, store.WaitsAskAgain.Seconds())
	if err != nil {
		return 0, err
	}
	var takeIns, analyses, runs []claimed
	for _, c := range rows {
		switch c.step {
		case processing.StepTakeIn:
			takeIns = append(takeIns, c)
		case "transcode", "package":
			runs = append(runs, c)
		default:
			analyses = append(analyses, c)
		}
	}
	taken, _, _, _ := s.dispatch(ctx, takeIns, true, asTakeIn)
	read, _, _, _ := s.dispatch(ctx, analyses, true, asReplaced)
	run, _, _, _ := s.dispatch(ctx, runs, true, asReencode)
	sent := taken + read + run
	if sent > 0 {
		log.Printf("retry: %d steps waited for a volume their worker has not mounted, and are sent again", sent)
	}
	return sent, nil
}
