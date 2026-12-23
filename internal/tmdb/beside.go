package tmdb

import (
	"context"
	"log"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a title's details file gives is the file's, not enrichment's (change
// L.C9): a match writes no such field, whether it is met for the first time, at
// a refresh or at a re-match.

// sidecarStore is what the store knows of the files beside titles.
type sidecarStore interface {
	SidecarFilesReady(ctx context.Context, q store.Querier) (bool, error)
	SidecarFilesOf(ctx context.Context, q store.Querier, item string) ([]store.SidecarFile, error)
	ReadSidecarsAgain(ctx context.Context, q store.Querier, item string) error
}

// writer is the pool, or a transaction on it, as enrichment writes a title's
// texts and genres.
type writer interface {
	dbtx
	Begin(ctx context.Context) (pgx.Tx, error)
}

// fromFile are the fields of a title its details file gives.
type fromFile struct{ title, year, description, rating, genres bool }

// writeBeside runs write with what the item's details file gives, the item's
// row locked, so that no scan writes between. Where nothing can be a file's,
// without migration 071 or with scan.sidecars off, write runs on the pool; off
// has the item's files read again once it is on, since enrichment may replace
// their values meanwhile. Nothing is written where what is the file's cannot be
// told.
func (s *Service) writeBeside(ctx context.Context, itemID string, write func(q writer, file fromFile)) {
	if s.sidecars == nil {
		write(s.pool, fromFile{})
		return
	}
	err := func() error {
		ready, err := s.sidecars.SidecarFilesReady(ctx, s.pool)
		if err != nil {
			return err
		}
		if !ready {
			write(s.pool, fromFile{})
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
			write(s.pool, fromFile{})
			return nil
		}
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, itemID); err != nil {
			return err
		}
		files, err := s.sidecars.SidecarFilesOf(ctx, tx, itemID)
		if err != nil {
			return err
		}
		has := store.DetailsGive(files).Fields()
		write(tx, fromFile{title: has[details.Title], year: has[details.Year], description: has[details.Description],
			rating: has[details.Rating], genres: has[details.Genres]})
		return tx.Commit(ctx)
	}()
	if err != nil {
		log.Printf("tmdb: the texts of %s could not be written beside what its details file gives: %v", itemID, err)
	}
}

// genresGone marks the context of an enrichment of a title whose genres were
// its details file's and are no longer: the match's replace them.
type genresGone struct{}

// EnrichAfterFile enriches a title again whose details file went or no longer
// gives a field, as a refresh does; with replaceGenres its genres become the
// match's.
func (s *Service) EnrichAfterFile(ctx context.Context, id string, replaceGenres bool) {
	if replaceGenres {
		ctx = context.WithValue(ctx, genresGone{}, true)
	}
	if status, message, err := s.EnrichOne(ctx, id); err != nil {
		log.Printf("tmdb: %s, whose details file changed, could not be enriched again: %v", id, err)
	} else if status == statusFailed {
		log.Printf("tmdb: %s, whose details file changed, could not be enriched again: %s", id, message)
	}
}
