package tmdb

import (
	"context"
	"log"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What an admin set by hand and what a title's details file gives are not
// enrichment's (change L.C9): a match writes no such field, whether it is met
// for the first time, at a refresh or at a re-match. Nor does enrichment search
// by a file's name for a title: which film or show a title is, and with it the
// age it is for, is decided by the name the scanner or an admin gave it.

// sidecarStore is what the store knows of the files beside titles and of the
// fields set by hand.
type sidecarStore interface {
	SidecarFilesReady(ctx context.Context, q store.Querier) (bool, error)
	SidecarFilesOf(ctx context.Context, q store.Querier, item string) ([]store.SidecarFile, error)
	HandFieldsOf(ctx context.Context, q store.Querier, item string) (map[string]bool, error)
	ReadSidecarsAgain(ctx context.Context, q store.Querier, item string) error
}

// writer is the pool, or a transaction on it, as enrichment writes a title's
// texts and genres.
type writer interface {
	dbtx
	Begin(ctx context.Context) (pgx.Tx, error)
}

// keeps are the fields of a title a match does not write. genresBack says that
// the item holds genres of a details file that is no longer read: the match's
// replace them.
type keeps struct {
	title, sorttitle, year, description, rating, genres bool
	genresBack                                          bool
}

// searchNameSQL reads the name and year of the items aliased i that enrichment
// searches by (store.SearchNameSQL); their own on a catalog without migration
// 071.
func (s *Service) searchNameSQL(ctx context.Context) (join, title, year string, err error) {
	if s.sidecars != nil {
		ready, err := s.sidecars.SidecarFilesReady(ctx, s.pool)
		if err != nil {
			return "", "", "", err
		}
		if ready {
			join, title, year = store.SearchNameSQL()
			return join, title, year, nil
		}
	}
	return "", "i.title", "i.year", nil
}

// writeBeside runs write with what a match may not write of the item, the
// item's row locked, so that neither a scan nor an admin writes between. On a
// catalog without migration 071 nothing is kept, and write runs on the pool.
// With scan.sidecars off the files keep nothing, the fields set by hand stay
// kept, and the item's files are read again once it is on, since enrichment may
// replace their values meanwhile. Nothing is written where what is kept cannot
// be told.
func (s *Service) writeBeside(ctx context.Context, itemID string, write func(q writer, keep keeps)) {
	if s.sidecars == nil {
		write(s.pool, keeps{})
		return
	}
	err := func() error {
		ready, err := s.sidecars.SidecarFilesReady(ctx, s.pool)
		if err != nil {
			return err
		}
		if !ready {
			write(s.pool, keeps{})
			return nil
		}
		on, err := library.ScanSidecars(ctx, s.pool)
		if err != nil {
			return err
		}
		if !on {
			if err := s.sidecars.ReadSidecarsAgain(ctx, s.pool, itemID); err != nil {
				return err
			}
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, itemID); err != nil {
			return err
		}
		hand, err := s.sidecars.HandFieldsOf(ctx, tx, itemID)
		if err != nil {
			return err
		}
		files, err := s.sidecars.SidecarFilesOf(ctx, tx, itemID)
		if err != nil {
			return err
		}
		has := store.DetailsGive(files).Fields()
		keep := keeps{title: hand[details.Title], year: hand[details.Year], description: hand[details.Description],
			rating: hand[details.Rating], genres: hand[details.Genres]}
		if on {
			keep.title = keep.title || has[details.Title]
			keep.year = keep.year || has[details.Year]
			keep.description = keep.description || has[details.Description]
			keep.rating = keep.rating || has[details.Rating]
			keep.genres = keep.genres || has[details.Genres]
		} else {
			keep.genresBack = has[details.Genres]
		}
		keep.sorttitle = keep.title || hand[store.HandSortTitle]
		write(tx, keep)
		return tx.Commit(ctx)
	}()
	if err != nil {
		log.Printf("tmdb: the texts of %s could not be written beside what an admin set and its details file gives: %v", itemID, err)
	}
}

// genresGone marks the context of an enrichment of a title whose genres were
// its details file's and are no longer, with the title's id: the match's
// replace them.
type genresGone struct{}

// replacesGenres reports whether the match's genres take the place of the
// item's, beyond what a re-match does: they were a file's that no longer gives
// them or is no longer read.
func replacesGenres(ctx context.Context, itemID string, keep keeps) bool {
	return keep.genresBack || ctx.Value(genresGone{}) == itemID
}

// EnrichAfterFile enriches a title again whose details file went or no longer
// gives a field, as a refresh does; with replaceGenres its genres become the
// match's.
func (s *Service) EnrichAfterFile(ctx context.Context, id string, replaceGenres bool) {
	if replaceGenres {
		ctx = context.WithValue(ctx, genresGone{}, id)
	}
	if status, message, err := s.EnrichOne(ctx, id); err != nil {
		log.Printf("tmdb: %s, whose details file changed, could not be enriched again: %v", id, err)
	} else if status == statusFailed {
		log.Printf("tmdb: %s, whose details file changed, could not be enriched again: %s", id, message)
	}
}
