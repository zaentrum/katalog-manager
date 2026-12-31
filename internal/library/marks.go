package library

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/processing"
)

// Analysable is the SQL condition that the analyzer can run the steps of the
// title item: a movie or an episode with a file of its own, which is no disc
// image, and, where sources says that migration 040 is in place, its original.
// The retries send no step of another (retry), and none is set waiting.
func Analysable(item string, sources bool) string {
	sql := `(EXISTS (SELECT 1 FROM com_nalet_katalog_items an WHERE an.id = ` + item + ` AND an.type IN ('movie', 'episode')
				AND to_jsonb(an)->>'coveredby' IS NULL)
			AND EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets anp WHERE anp.item_id = ` + item + ` AND anp.isprimary = true)
			AND NOT ` + processing.DiscImageOf(item)
	if sources {
		sql += ` AND NOT ` + OriginalGone(item)
	}
	return sql + `)`
}

// LookMarksUp has the marks of the titles ids that were looked up by their match
// looked up again, by the one they have now, in tx, which holds their rows: the
// step waits, saying so (processing.NewMatchNote), and the retries send it. Of a
// title nothing can be analysed of any more (Analysable) it is skipped, saying
// why. A step that waits already is left where it can be run, and one that does
// not apply always. legacy says that the steps' table lacks migration 033
// (processing.Steps.Legacy).
func LookMarksUp(ctx context.Context, tx pgx.Tx, legacy bool, ids ...string) error {
	var sources bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_itemsources') IS NOT NULL AND EXISTS (
			SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('com_nalet_katalog_playbackassets') AND attname = 'sourceid'
				AND NOT attisdropped)`).Scan(&sources); err != nil {
		return err
	}
	retries, quiet := "", ""
	if !legacy {
		retries = `, failures = 0, nextretryat = NULL, dispatchedat = NULL, runid = NULL`
		quiet = `, factquiet = statement_timestamp()` // nothing ran
	}
	can := Analysable("s.item_id", sources)
	ended := []string{processing.StatusDone, processing.StatusSkipped, processing.StatusFailed, processing.StatusInProgress}
	// Those that can wait first: the others are what is left.
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps s SET status = 'pending', startedat = NULL,
			finishedat = NULL, error = NULL, details = $2, modifiedat = now()`+retries+`
		WHERE s.item_id = ANY($1) AND s.step = 'tidb' AND s.status = ANY($3::text[]) AND `+can, ids, processing.NewMatchNote, ended); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps s SET status = 'skipped', finishedat = now(),
			error = NULL, details = $2, modifiedat = now()`+retries+quiet+`
		WHERE s.item_id = ANY($1) AND s.step = 'tidb' AND (s.status = ANY($3::text[]) OR s.status = 'pending' AND s.details = $4)
			AND NOT `+can, ids, processing.NoFileNote, ended, processing.NewMatchNote)
	return err
}
