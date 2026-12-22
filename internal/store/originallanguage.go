package store

import (
	"context"

	"github.com/zaentrum/katalog-manager/db/migrations"
)

// EnsureOriginalLanguage applies db/migrations/069_original_language.sql when
// the items have no column for a title's original language. The check comes
// first for the reason EnsurePeople gives.
func (s *Store) EnsureOriginalLanguage(ctx context.Context) error {
	var ready bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute
		WHERE attrelid = to_regclass('com_nalet_katalog_items') AND attname = 'originallanguage'
		  AND NOT attisdropped)`).Scan(&ready); err != nil || ready {
		return err
	}
	_, err := s.pool.Exec(ctx, migrations.OriginalLanguage)
	return err
}
