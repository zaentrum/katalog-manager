package tmdb

import (
	"context"
	"fmt"
	"log"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// An id a title's details file gives settles its match (change L.C11 of the
// specification, store/fileids.go): a TMDB id is the match, an IMDb or TheTVDB
// id is asked for, and such a title is never searched by its name. A match by
// hand is a person's: the files' ids have no say in it. With scan.sidecars
// off nothing of this happens.

type (
	// handMatch marks the context of a match by hand.
	handMatch struct{}
	// noName marks the context of a look-up of a title whose file gave an id.
	noName struct{}
)

// filesRead reports whether the files beside titles are read: the catalog has
// what keeps them and who set an id, and scan.sidecars is on.
func (s *Service) filesRead(ctx context.Context) (bool, error) {
	if s.sidecars == nil || !s.handedReady(ctx) {
		return false, nil
	}
	ready, err := s.sidecars.SidecarFilesReady(ctx, s.pool)
	if err != nil || !ready {
		return false, err
	}
	return library.ScanSidecars(ctx, s.pool)
}

// filesOn is filesRead where no answer is taken for no: what asks it then does
// as without the files.
func (s *Service) filesOn(ctx context.Context) bool {
	on, err := s.filesRead(ctx)
	if err != nil {
		log.Printf("tmdb: whether the files beside titles are read could not be told: %v", err)
	}
	return on
}

// followFiles gives the title id of the type typ the ids of its details files
// before it is looked up, asking TMDB where only it can tell whether they name
// the title's match. The context it answers says that the title is not to be
// searched by name. A status ends the look-up: what the files say, or TMDB,
// could not be read, and is asked again later.
func (s *Service) followFiles(ctx context.Context, id, typ string) (_ context.Context, status, message string) {
	if ctx.Value(handMatch{}) != nil {
		return ctx, "", ""
	}
	fail := func(msg string) (context.Context, string, string) {
		s.markStatus(ctx, id, "failed", &msg)
		return ctx, statusFailed, msg
	}
	on, err := s.filesRead(ctx)
	if err != nil {
		return fail("whether its details file is read could not be told: " + err.Error())
	}
	if !on {
		return ctx, "", ""
	}
	var gave map[string]string
	var did store.FileIDs
	var byID bool
	// held runs do with the title's row held, unless the title is locked.
	held := func(do func(tx pgx.Tx, locked bool) error) error {
		return store.Again(func() error {
			return s.inTxOf(ctx, id, func(tx pgx.Tx) error {
				var locked bool
				if err := tx.QueryRow(ctx, `SELECT COALESCE(bool_or(metadatalocked), false) FROM com_nalet_katalog_items
					WHERE id = $1`, id).Scan(&locked); err != nil {
					return err
				}
				return do(tx, locked)
			})
		})
	}
	if err := held(func(tx pgx.Tx, locked bool) error {
		records, err := s.sidecars.SidecarFilesOf(ctx, tx, id)
		if err != nil {
			return err
		}
		gave, did = store.DetailsGive(records).IDs, store.FileIDs{}
		// A title holds a file's id also once the file is gone.
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids
			WHERE item_id = $1 AND source IN ('tmdb', 'imdb', 'tvdb') AND setby IN ($2, $3))`,
			id, store.ByDetails, store.ByDetailsUnknown).Scan(&byID); err != nil {
			return err
		}
		if !locked {
			if did, err = s.sidecars.FollowFileIDs(ctx, tx, id, typ, gave); err != nil {
				return err
			}
		}
		byID = byID || len(gave) > 0 && !did.Held
		return nil
	}); err != nil {
		return fail("the ids of its details file could not be kept: " + err.Error())
	}
	if byID {
		ctx = context.WithValue(ctx, noName{}, true)
	}
	if !did.Ask || !s.tmdb.enabled() {
		return ctx, "", ""
	}
	var tmdbID int64
	var otherKind bool
	for _, src := range []string{"imdb", "tvdb"} {
		if gave[src] == "" || tmdbID != 0 {
			continue
		}
		found, other, err := s.tmdb.findOf(ctx, src, gave[src], typ)
		if err != nil {
			return fail("TMDB could not be asked for the title of its details file's ids: " + err.Error())
		}
		tmdbID, otherKind = found, otherKind || other
	}
	if tmdbID == 0 && otherKind {
		log.Printf("tmdb: the details file of %s, a %s, gives the id of another kind of title; its match stays", id, typ)
		return ctx, "", ""
	}
	if tmdbID == 0 {
		log.Printf("tmdb: TMDB knows no title of the ids of the details file of %s: %s", id, fmt.Sprint(gave))
	}
	if err := held(func(tx pgx.Tx, locked bool) error {
		if locked {
			return nil
		}
		return s.sidecars.AnsweredFileIDs(ctx, tx, id, typ, gave, tmdbID)
	}); err != nil {
		return fail("the ids of its details file could not be kept: " + err.Error())
	}
	return ctx, "", ""
}

// claimedByFile marks the TMDB id tmdbID, found by an id of the title's
// details file, as the files'.
func (s *Service) claimedByFile(ctx context.Context, id string, tmdbID int64) {
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $3
		WHERE item_id = $1 AND source = 'tmdb' AND btrim(externalid) = $2::text AND setby IS NULL`,
		id, fmt.Sprint(tmdbID), store.ByDetails); err != nil {
		log.Printf("tmdb: that the match of %s is its details file's could not be kept: %v", id, err)
	}
}

// fileIDUnknown notes that TMDB knows no title of the title's TMDB id, where a
// details file gave it, and reports whether one did: the title then counts as
// not found, not as one that could not be looked up.
func (s *Service) fileIDUnknown(ctx context.Context, id string) bool {
	if !s.handedReady(ctx) {
		return false
	}
	tag, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $2
		WHERE item_id = $1 AND source = 'tmdb' AND setby IN ($2, $3)`, id, store.ByDetailsUnknown, store.ByDetails)
	if err != nil {
		log.Printf("tmdb: that TMDB knows no title of the id of %s could not be kept: %v", id, err)
		return false
	}
	return tag.RowsAffected() > 0
}

// fileIDKnown takes back fileIDUnknown's note once TMDB answers the title.
func (s *Service) fileIDKnown(ctx context.Context, id string) {
	if !s.handedReady(ctx) {
		return
	}
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $3
		WHERE item_id = $1 AND source = 'tmdb' AND setby = $2`, id, store.ByDetailsUnknown, store.ByDetails); err != nil {
		log.Printf("tmdb: that TMDB knows the id of %s could not be kept: %v", id, err)
	}
}

// filesIDs are the ids the details files of the title give now, "" for none:
// a scan that changes them while the title is looked up has it looked up
// again.
func (s *Service) filesIDs(ctx context.Context, id string) (string, error) {
	if s.sidecars == nil {
		return "", nil
	}
	ready, err := s.sidecars.SidecarFilesReady(ctx, s.pool)
	if err != nil || !ready {
		return "", err
	}
	records, err := s.sidecars.SidecarFilesOf(ctx, s.pool, id)
	if err != nil {
		return "", err
	}
	if ids := store.DetailsGive(records).IDs; len(ids) > 0 {
		return fmt.Sprint(ids), nil // a map prints in the order of its keys
	}
	return "", nil
}
