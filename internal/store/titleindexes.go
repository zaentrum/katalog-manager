package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// The indexes of the list of titles (db/migrations/067_title_pages.sql): a
// page of the order it opens in, and of the order by title, is read from one.
// The list answers without them, so the service builds them in the background
// (EnsureTitleIndexes), as the catalog search builds its own, one build at a
// time between the two.

// titleIndexes are 067's indexes.
func titleIndexes() ([]searchIndex, error) {
	_, indexes, err := splitIndexes("067", migrations.TitlePages)
	return indexes, err
}

// allValid reports whether every one of the indexes is there and valid.
func allValid(ctx context.Context, q querier, indexes []searchIndex) (bool, error) {
	states, _, err := searchIndexStates(ctx, q, indexes)
	if err != nil {
		return false, err
	}
	for _, ix := range indexes {
		if states[ix.name] != indexValid {
			return false, nil
		}
	}
	return true, nil
}

// TitleIndexesReady reports whether migration 067 is in place.
func (s *Store) TitleIndexesReady(ctx context.Context) (bool, error) {
	indexes, err := titleIndexes()
	if err != nil {
		return false, err
	}
	return allValid(ctx, s.pool, indexes)
}

// EnsureTitleIndexes applies db/migrations/067_title_pages.sql where an index
// of it is missing or a build of it was cut short, each CONCURRENTLY, so that
// no write of the catalog waits for a build. Each step is said through logf.
func (s *Store) EnsureTitleIndexes(ctx context.Context, logf func(format string, args ...any)) error {
	indexes, err := titleIndexes()
	if err != nil {
		return err
	}
	if ready, err := allValid(ctx, s.pool, indexes); err != nil || ready {
		return err
	}
	// The catalog search's lock: two builds on one table wait for each other.
	conn, done, err := s.buildingSession(ctx, catalogSearchLock)
	if err != nil {
		return err
	}
	defer done()
	// Another instance may have built them while this one waited.
	states, _, err := searchIndexStates(ctx, conn, indexes)
	if err != nil {
		return err
	}
	for _, ix := range indexes {
		if err := buildIndex(ctx, conn, ix, states[ix.name], "list of titles (067)", logf); err != nil {
			return err
		}
	}
	return nil
}
