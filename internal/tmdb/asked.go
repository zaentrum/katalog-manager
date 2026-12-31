package tmdb

// What a caller says of the match a title has as they match it by hand (change
// K.C50): what they saw of it, and that the title's file is another movie than
// that. Both are looked at in the transaction that writes, with the match held.
// Who describes the title by hand says what they saw, too (describe.go).

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// refusesNow is why ask is refused as the title of the type typ stands, before
// anything is asked of TMDB; nil where it is not.
func (s *Service) refusesNow(ctx context.Context, id, typ string, ask store.MatchAsk) error {
	if ask.None() {
		return nil
	}
	if typ == "season" && ask.FileWrong {
		return store.NotForSeries(id)
	}
	if typ != "movie" && typ != "series" {
		return refusedType(id)
	}
	if !s.wholeReady(ctx) {
		return errors.New("the migrations of the matches (090, 092) are not all applied")
	}
	h, ok, err := store.ReadMatch(ctx, s.pool, id)
	if err != nil || !ok {
		return err
	}
	return h.Refuses(ask)
}

// askedIn holds in tx the title and its match, refuses what is said of it where
// that is not so, and answers the match with the id of the title's file.
func askedIn(ctx context.Context, tx pgx.Tx, m *newMatch) (was store.HeldMatch, source string, err error) {
	var id string
	err = tx.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, m.id).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return was, "", errNoTitle
	}
	if err != nil {
		return was, "", err
	}
	if was, err = store.HoldMatch(ctx, tx, m.id); err != nil {
		return was, "", err
	}
	if err := was.Refuses(m.ask); err != nil {
		return was, "", err
	}
	if !m.ask.FileWrong {
		return was, "", nil
	}
	if was.Is(m.tmdbExt(), m.imdbID()) {
		return was, "", store.SameMatch(m.id)
	}
	source, err = was.Source()
	return was, source, err
}

// putAsked is putMatchIn of a match by hand with what its caller said of the one
// the title had: the fact of the new match comes first, then that the one before
// is missing.
func (s *Service) putAsked(ctx context.Context, tx pgx.Tx, m *newMatch) error {
	was, source, err := askedIn(ctx, tx, m)
	if err != nil {
		return err
	}
	if err := s.putMatchIn(ctx, tx, m); err != nil || !m.ask.FileWrong {
		return err
	}
	return store.TellFileWrong(ctx, tx, was, store.FileIsOther, source, true)
}
