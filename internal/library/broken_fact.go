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

// VersionBroken reports whether err, of a check of the files of the version in
// the folder dir, begun at since, says that the version is broken: it found
// something (FoundBroken), ctx has not ended, and it is not the volume that was
// away. That is asked of the storage's mark, then of the library's folder of
// the storage dir lies on, which holds movies/ or series/ where its volume is
// there, and, where a file is missing, of that file once more: there now, the
// volume came back in between. The mark alone says nothing where the catalog
// has one storage.
func VersionBroken(ctx context.Context, p Paths, dir string, since time.Time, err error) bool {
	var b *Broken
	if ctx.Err() != nil || dir == "" || !FoundBroken(err) || !errors.As(err, &b) {
		return false
	}
	if storage.WasAway(ctx, since, dir) != nil {
		return false
	}
	if holds, unread := holdsTitles(p.Holding(dir).Root); unread != nil || !holds {
		return false
	}
	if NotThere(b.Cause) {
		_, again := storage.Stat(b.File)
		return NotThere(again)
	}
	return true
}

// TellBroken writes the fact that a full check of the version id, begun at
// since, found it broken as err says (catalog.version.verified): nothing where
// err says less (VersionBroken, of the library p), or where the version is no
// longer the one that was read, complete in the folder dir and of the package
// pkg ("": not asked). No column says it, so the statement does. It stops
// nothing: where it can't be written, the log says so.
func TellBroken(ctx context.Context, q execer, p Paths, id, dir, pkg string, since time.Time, err error) {
	if !VersionBroken(ctx, p, dir, since, err) {
		return
	}
	if _, err := q.Exec(ctx, `SELECT fact_write('catalog.version.verified', v.item_id, NULL,
			jsonb_build_object('outcome', 'broken', 'versionId', v.id))
		FROM com_nalet_katalog_itemversions v WHERE v.id = $1 AND v.dir = $2 AND v.state = 'complete'
		  AND ($3 = '' OR v.packageid = $3)`, id, dir, pkg); err != nil && ctx.Err() == nil {
		log.Printf("library: that version %s was found broken could not be told: %v", id, err)
	}
}
