package library

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// FoundBroken reports whether err, of a check of a version's files, says that
// one is missing or is not what its chain says, or that there is one too many:
// what the check found, not that it could not be made (a read that failed).
func FoundBroken(err error) bool {
	var b *Broken
	return errors.As(err, &b) && (b.Cause == nil || NotThere(b.Cause))
}

// TellBroken writes the fact that a full check of the version id, begun at
// since, found it broken as err says (catalog.version.verified): nothing where
// err says less (FoundBroken), where ctx ended or its storage was away
// meanwhile, or where the version is no longer the one that was read, complete
// in the folder dir and of the package pkg ("": not asked). No column says it,
// so the statement does. It stops nothing: where it can't be written, the log
// says so.
func TellBroken(ctx context.Context, q execer, id, dir, pkg string, since time.Time, err error) {
	if ctx.Err() != nil || dir == "" || !FoundBroken(err) || storage.WasAway(ctx, since, dir) != nil {
		return
	}
	if _, err := q.Exec(ctx, `SELECT fact_write('catalog.version.verified', v.item_id, NULL,
			jsonb_build_object('outcome', 'broken', 'versionId', v.id))
		FROM com_nalet_katalog_itemversions v WHERE v.id = $1 AND v.dir = $2 AND v.state = 'complete'
		  AND ($3 = '' OR v.packageid = $3)`, id, dir, pkg); err != nil && ctx.Err() == nil {
		log.Printf("library: that version %s was found broken could not be told: %v", id, err)
	}
}
