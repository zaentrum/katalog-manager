package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// What a title's files say is in them (K.C43) needs of the catalog: where each
// file's record lies, the check of its package, and the subtitles added later.

// FileRecords are what the catalog knows of a title's records.
type FileRecords struct {
	// Source and Version are the source and the version of a playback asset,
	// by the asset's id.
	Source, Version map[string]string
	// RecordDir is the folder of a source's record, by the source's id.
	RecordDir map[string]string
	// Checked is when a version was verified last and how far, and Dir its
	// folder, by the version's id.
	Checked map[string]Check
	Dir     map[string]string
	// Current is the id of the version whose package is complete, "" for none.
	Current string
	// Plays is that the title has a file it plays as it is, PlaysFrom that
	// file's source, "" where it names none. MadeFrom is the deleted original
	// the current version was made from, "" for none.
	Plays               bool
	PlaysFrom, MadeFrom string
}

// Corrected is the source an admin's language of a track is of: the title's
// present original, and where it has none any more, the deleted one its package
// was made from; "" for none.
func (r FileRecords) Corrected() string {
	if r.Plays {
		return r.PlaysFrom
	}
	return r.MadeFrom
}

// Check is one verification of a version, and what the last one that failed
// found, while none since found it whole.
type Check struct {
	At    *time.Time
	Level *string

	FailedAt                        *time.Time
	Failure, FailedFile, FailedHow *string
}

// FileRecordsOf reads them of the title itemID; a catalog without the library's
// tables (migration 040) knows none.
func (s *Store) FileRecordsOf(ctx context.Context, itemID string) (FileRecords, error) {
	out := FileRecords{Source: map[string]string{}, Version: map[string]string{}, RecordDir: map[string]string{},
		Checked: map[string]Check{}, Dir: map[string]string{}}
	rows, err := s.pool.Query(ctx, `SELECT 'asset', id, sourceid, versionid, NULL::timestamptz,
				CASE WHEN isprimary AND COALESCE(kind, 'primary') = 'primary' THEN 'primary' END,
				NULL::timestamptz, NULL::text, NULL::text, NULL::text
			FROM com_nalet_katalog_playbackassets WHERE item_id = $1
		UNION ALL SELECT 'source', id, recorddir, NULL, NULL, NULL, NULL, NULL, NULL, NULL FROM `+SourcesTable+` WHERE item_id = $1
		UNION ALL SELECT 'version', id, state, dir, verifiedat, verifiedlevel, failedat, failure, failedfile, failedhow
			FROM `+VersionsTable+` WHERE item_id = $1
		UNION ALL (SELECT 'madefrom', s.id, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL FROM `+VersionsTable+` v
			JOIN `+SourcesTable+` s ON s.item_id = v.item_id AND s.id = ANY(v.sourceids) AND s.state = 'deleted'
			WHERE v.item_id = $1 AND v.state = 'complete' ORDER BY array_position(v.sourceids, s.id) LIMIT 1)`,
		itemID)
	if err != nil {
		return out, noRecords(err)
	}
	var kind, id string
	var a, b, level, failure, file, how *string
	var at, failedAt *time.Time
	_, err = pgx.ForEachRow(rows, []any{&kind, &id, &a, &b, &at, &level, &failedAt, &failure, &file, &how}, func() error {
		switch kind {
		case "asset":
			if a != nil {
				out.Source[id] = *a
			}
			if b != nil {
				out.Version[id] = *b
			}
			if level != nil {
				out.Plays, out.PlaysFrom = true, out.Source[id]
			}
		case "source":
			if a != nil {
				out.RecordDir[id] = *a
			}
		case "version":
			out.Checked[id] = Check{At: utc(at), Level: level, FailedAt: utc(failedAt), Failure: failure,
				FailedFile: file, FailedHow: how}
			if b != nil {
				out.Dir[id] = *b
			}
			if a != nil && *a == "complete" {
				out.Current = id
			}
		case "madefrom":
			out.MadeFrom = id
		}
		return nil
	})
	return out, noRecords(err)
}

// noRecords is nil for a catalog that has not the library's tables.
func noRecords(err error) error {
	if undefinedTable(err) || undefinedColumn(err) {
		return nil
	}
	return err
}

// AddedSubtitle is a subtitle added to a title after its file was made.
type AddedSubtitle struct {
	Lang, Format, VersionID *string
	Forced, SDH             bool
}

// AddedSubtitles lists those of the title itemID, by language; a catalog
// without them (migration 048) has none.
func (s *Store) AddedSubtitles(ctx context.Context, itemID string) ([]AddedSubtitle, error) {
	rows, err := s.pool.Query(ctx, `SELECT lang, format, versionid, COALESCE(isforced, false), COALESCE(issdh, false)
		FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 AND COALESCE(origin, '') <> ''
		ORDER BY lang, id`, itemID)
	if err != nil {
		return nil, noRecords(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (AddedSubtitle, error) {
		var x AddedSubtitle
		err := r.Scan(&x.Lang, &x.Format, &x.VersionID, &x.Forced, &x.SDH)
		return x, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return out, noRecords(err)
}
