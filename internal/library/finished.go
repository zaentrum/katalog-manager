package library

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// claimOver is after how long a read that was handed out, and never reported, holds
// its title up no more, whatever its lease: the backfill that ends its claim may be
// off.
const claimOver = 24 * time.Hour

// Finished says whether the title pl is finished (“Finished titles” of the
// specification): nothing works on its files, or will without being asked. ids are
// the title and the episodes its file covers besides. The answer is "" where it is,
// store.MoveForWork or store.MoveForOriginal, which it waits for, or
// store.StaysFileGone where it has no whole version and nothing makes one.
//
// It asks the catalog alone, and may be asked in a transaction that holds the
// title's lock. An original in the trash is on a disk: OriginalInTrash.
func Finished(ctx context.Context, q Querier, set Settings, pl Place, ids []string, now time.Time) (string, error) {
	var work bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s WHERE s.item_id = ANY($1) AND s.step <> 'retire'
				AND (s.status IN ('pending', 'in_progress') OR s.status = 'failed' AND s.nextretryat IS NOT NULL))
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_pictureareas c WHERE c.item_id = ANY($1) AND c.claimedat > $2)
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_chapterreads c WHERE c.item_id = ANY($1) AND c.claimedat > $2)
			OR EXISTS (SELECT 1 FROM `+sourceCaptionsTable+` c JOIN com_nalet_katalog_itemsources s ON s.id = c.source_id
				WHERE s.item_id = ANY($1) AND c.claimedat > $2)
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v WHERE v.item_id = ANY($1) AND (v.state = 'superseded'
				OR v.state = 'building' AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s
					WHERE s.item_id = v.item_id AND s.step IN ('transcode', 'package', 'takein') AND s.status = 'failed' AND s.nextretryat IS NULL)))
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_reencodequeue r WHERE r.item_id = ANY($1) AND r.state IN ('queued', 'sent'))
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemextras x WHERE x.item_id = ANY($1) AND x.removedat IS NULL
				AND (x.state NOT IN ('ready', 'failed', 'missing') OR x.state = 'failed' AND x.nextretryat IS NOT NULL))`,
		ids, now.Add(-claimOver)).Scan(&work); err != nil {
		return "", err
	}
	if !work {
		var err error
		if work, err = store.PlacePromised(ctx, q, ids); err != nil {
			return "", err
		}
	}
	if work {
		return store.MoveForWork, nil
	}
	if pl.Type == "series" {
		return "", nil
	}
	var whole bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions
		WHERE item_id = $1 AND state IN ('complete', 'taken') AND dir IS NOT NULL)`, pl.ID).Scan(&whole); err != nil {
		return "", err
	}
	if !whole {
		return store.StaysFileGone, nil
	}
	due, err := originalDue(ctx, q, set, pl, now)
	if err != nil || !due {
		return "", err
	}
	return store.MoveForOriginal, nil
}

// originalDue reports whether an original of the title pl is being retired, or
// will be: on the first storage, where the retire job works, one its setting has go
// and one another file took the place of, unless a hold keeps it, or the deletion
// gate. What the job still waits for, a delay or a read, does not count: it goes
// then.
func originalDue(ctx context.Context, q Querier, set Settings, pl Place, now time.Time) (due bool, err error) {
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources WHERE item_id = $1 AND state = 'retiring')
		OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1 AND step = 'retire' AND status = 'in_progress')`,
		pl.ID).Scan(&due); err != nil || due || pl.Storage != "" {
		return due, err
	}
	if set.DeleteOriginals() {
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $4 AND step = 'retire'
				AND (status = 'pending' OR status = 'failed' AND nextretryat IS NOT NULL))
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources s `+dueFrom+` AND s.item_id = $4)`,
			0.0, now, processing.OriginalSteps, pl.ID).Scan(&due); err != nil || due {
			return due, err
		}
	}
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources s JOIN com_nalet_katalog_items i ON i.id = s.item_id
		JOIN com_nalet_katalog_itemversions v ON v.item_id = s.item_id AND v.state = 'complete' AND NOT (s.id = ANY(v.sourceids))
		WHERE s.item_id = $1 AND s.state = 'superseded' AND s.supersededby IS NOT NULL AND NOT i.retirehold
		  AND s.supersededdecision IS DISTINCT FROM 'keep'
		  AND (s.supersededhold IS NULL OR s.supersededdecision = 'accept' OR s.supersededholdfor IS DISTINCT FROM v.id
			OR s.supersededholdcheck IS DISTINCT FROM `+strconv.Itoa(RecordLogic)+`))`, pl.ID).Scan(&due)
	return due, err
}

// RecordedSum is the SHA-256 the record in the source folder dir has of its
// original, hex, "" where it says none or is not there.
func RecordedSum(dir string) (string, error) {
	b, err := storage.ReadFile(filepath.Join(dir, "source.json"))
	if NotThere(err) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	rec, err := DecodeDoc(b)
	if err != nil {
		return "", nil // its size and its quick hash are in the catalog too
	}
	sum := strings.TrimPrefix(str(pyDict(pyGet(pyDict(pyGet(rec, "file")), "fixity")), "sha256"), "sha256:")
	if len(sum) != 64 {
		return "", nil
	}
	return strings.ToLower(sum), nil
}

// OriginalInTrash reports whether an original of the title item still lies in the
// trash of its storage, where it waits out library.trash.grace. It asks the disk.
func OriginalInTrash(ctx context.Context, q Querier, item string) (bool, error) {
	var paths []string
	if err := q.QueryRow(ctx, `SELECT COALESCE(array_agg(trashpath), '{}') FROM com_nalet_katalog_itemsources
		WHERE item_id = $1 AND trashpath IS NOT NULL`, item).Scan(&paths); err != nil {
		return false, err
	}
	for _, path := range paths {
		if _, err := storage.Lstat(path); err == nil {
			return true, nil
		} else if !NotThere(err) {
			return false, err
		}
	}
	return false, nil
}
