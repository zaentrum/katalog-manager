package tmdb

import (
	"context"
	"errors"
	"log"
	"regexp"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What an admin set by hand and what a title's details file gives are not
// enrichment's (change L.C9): a match writes no such field, whether it is met
// for the first time, at a refresh or at a re-match. Nor does enrichment search
// by a file's name for a title, also not where a match by hand sends it: which
// film or show a title is, and with it the age it is for, is decided by the
// name the scanner or an admin gave it.

// sidecarStore is what the store knows of the files beside titles and of the
// fields set by hand.
type sidecarStore interface {
	SidecarFilesReady(ctx context.Context, q store.Querier) (bool, error)
	SidecarFilesOf(ctx context.Context, q store.Querier, item string) ([]store.SidecarFile, error)
	HandFieldsOf(ctx context.Context, q store.Querier, item string) (map[string]bool, error)
	ReadSidecarsAgain(ctx context.Context, q store.Querier, item string) error
	FileNameOf(ctx context.Context, q store.Querier, item string) (store.FileName, error)
	GenresGone(ctx context.Context, q store.Querier, item string) (bool, error)
	ForgetGenresGone(ctx context.Context, q store.Querier, item string) error
	TitleFieldsReady(ctx context.Context, q store.Querier) (bool, error)
	SettleFieldSources(ctx context.Context, q store.Querier, item string) error
	BackOfLocked(ctx context.Context, q store.Querier, item string) (map[string]bool, error)
	GiveFileIDs(ctx context.Context, tx pgx.Tx, item, typ string, gave map[string]string) ([]store.TakenID, error)
	KeepFileIDs(ctx context.Context, tx pgx.Tx, item, typ string, gave map[string]string) ([]store.TakenID, error)
	ReplaceFileIDs(ctx context.Context, tx pgx.Tx, item, typ string, ids map[string]string) error
}

// writer is the pool, or a transaction on it, as enrichment writes a title's
// texts and genres.
type writer interface {
	dbtx
	Begin(ctx context.Context) (pgx.Tx, error)
}

// keeps are the fields of a title a match does not write. genresBack says that
// the item holds genres of a details file that gives them no more, or that is
// no longer read: the match's replace them. names says that the catalog keeps
// what titles are called apart from their files (migration 071), and that the
// title was not handed over since the match was looked up (handedSince). fields
// says that each field notes its source and a lock keeps the texts as fields set
// by hand (migration 076); without it a locked title keeps all of its texts.
type keeps struct {
	title, sorttitle, year, description, rating, genres bool
	tagline, original                                   bool
	genresBack, names                                   bool
	fields, locked                                      bool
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

// typedTitle is the title a match by hand sends, or "" where it is the one a
// details file gave the item, with or without the item's year: the item's own
// name is searched then. The file's year sent with the item's own title is
// left out too.
func (s *Service) typedTitle(ctx context.Context, itemID, sent string) (string, error) {
	sent = strings.TrimSpace(sent)
	if sent == "" || s.sidecars == nil {
		return sent, nil
	}
	ready, err := s.sidecars.SidecarFilesReady(ctx, s.pool)
	if err != nil || !ready {
		return sent, err
	}
	n, err := s.sidecars.FileNameOf(ctx, s.pool, itemID)
	if err != nil {
		return "", err
	}
	words := func(t string) string { return strings.ToLower(strings.Join(strings.Fields(t), " ")) }
	name, year := words(sent), 0
	if m := yearAtEndRE.FindStringSubmatch(name); m != nil {
		name = strings.TrimSpace(strings.TrimSuffix(name, m[0]))
		year, _ = strconv.Atoi(m[1])
	}
	if n.FileTitle != nil {
		file := words(*n.FileTitle)
		itsYear := func(y *int) bool { return y != nil && *y == year }
		if words(sent) == file || name == file && (year == 0 || itsYear(n.Year) || itsYear(n.FileYear)) {
			return "", nil
		}
	}
	if n.FileYear != nil && year == *n.FileYear && name == words(n.Title) {
		return n.Title, nil
	}
	return sent, nil
}

var yearAtEndRE = regexp.MustCompile(`\s*\((\d{4})\)$`)

// writeBeside runs write with what a match may not write of the item, the
// item's row locked, so that neither a scan nor an admin writes between. On a
// catalog without migration 071 nothing is kept, and write runs on the pool.
// With scan.sidecars off the files keep nothing, the fields set by hand stay
// kept, and the item's files are read again once it is on, since enrichment may
// replace their values meanwhile. Nothing is written where what is kept cannot
// be told. write answers whether it replaced the item's genres. writeBeside
// reports whether what write wrote stands.
func (s *Service) writeBeside(ctx context.Context, itemID string, write func(q writer, keep keeps) (replaced bool)) (wrote bool) {
	if s.sidecars == nil {
		write(s.pool, keeps{})
		return true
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
		keep, gone, found, err := s.keepsIn(ctx, tx, itemID, on)
		if err != nil {
			return err
		}
		if !found {
			return nil // the title went meanwhile
		}
		if write(tx, keep) && gone {
			if err := s.sidecars.ForgetGenresGone(ctx, tx, itemID); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		log.Printf("tmdb: the texts of %s could not be written beside what an admin set and its details file gives: %v", itemID, err)
	}
	return err == nil
}

// keepsIn holds the item's row in tx and tells what a match may not write of it
// (on: the files beside titles are read), and whether its genres are those of a
// file that gives them no more. It notes the source of each field as it stands.
// found false: there is no such item any more.
func (s *Service) keepsIn(ctx context.Context, tx pgx.Tx, itemID string, on bool) (keep keeps, gone, found bool, err error) {
	var locked bool
	err = tx.QueryRow(ctx, `SELECT COALESCE(metadatalocked, false) FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`,
		itemID).Scan(&locked)
	if errors.Is(err, pgx.ErrNoRows) {
		return keep, false, false, nil
	}
	if err != nil {
		return keep, false, false, err
	}
	fail := func(err error) (keeps, bool, bool, error) { return keeps{}, false, true, err }
	if gone, err = s.sidecars.GenresGone(ctx, tx, itemID); err != nil {
		return fail(err)
	}
	hand, err := s.sidecars.HandFieldsOf(ctx, tx, itemID)
	if err != nil {
		return fail(err)
	}
	files, err := s.sidecars.SidecarFilesOf(ctx, tx, itemID)
	if err != nil {
		return fail(err)
	}
	has := store.DetailsGive(files).Fields()
	keep = keeps{title: hand[details.Title], year: hand[details.Year], description: hand[details.Description],
		rating: hand[details.Rating], genres: hand[details.Genres], tagline: hand[store.FieldTagline],
		original: hand[details.OriginalTitle] || on && has[details.OriginalTitle], locked: locked}
	if keep.fields, err = s.sidecars.TitleFieldsReady(ctx, tx); err != nil {
		return fail(err)
	}
	if err := s.sidecars.SettleFieldSources(ctx, tx, itemID); err != nil {
		return fail(err)
	}
	if on {
		keep.title = keep.title || has[details.Title]
		keep.year = keep.year || has[details.Year]
		keep.description = keep.description || has[details.Description]
		keep.rating = keep.rating || has[details.Rating]
		keep.genres = keep.genres || has[details.Genres]
	}
	back := map[string]bool{details.Genres: !locked}
	if locked && keep.fields {
		if back, err = s.sidecars.BackOfLocked(ctx, tx, itemID); err != nil {
			return fail(err)
		}
	}
	keep.genresBack = back[details.Genres] && (gone || !on && has[details.Genres])
	keep.sorttitle = keep.title || hand[store.HandSortTitle]
	since, err := handedSince(ctx, tx, itemID)
	if err != nil {
		return fail(err)
	}
	keep.names = !since
	return keep, gone, true, nil
}

// keepMatchName keeps a series' match's name and year, through q, as what it
// is called apart from its files (store.KeepMatchName).
func keepMatchName(ctx context.Context, q writer, itemID string, keep keeps, title, sort *string, year *int) {
	if !keep.names || title == nil || sort == nil {
		return
	}
	// In its own savepoint: one that fails leaves the match's other writes.
	if err := pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		return store.KeepMatchName(ctx, tx, itemID, *title, *sort, year)
	}); err != nil {
		log.Printf("tmdb: the name of the match of %s could not be kept: %v", itemID, err)
	}
}

// EnrichAfterFile enriches a title again whose details file went or no longer
// gives a field, or whose files' ids ask for it, as a refresh does; one at a
// time over the whole catalog, so that many files put right at once ask TMDB no
// faster than one.
func (s *Service) EnrichAfterFile(ctx context.Context, id string) {
	s.afterFile.Lock()
	defer s.afterFile.Unlock()
	if ctx.Err() != nil {
		return
	}
	if status, message, err := s.EnrichOne(ctx, id); err != nil {
		log.Printf("tmdb: %s, whose details file changed, could not be enriched again: %v", id, err)
	} else if status == statusFailed {
		log.Printf("tmdb: %s, whose details file changed, could not be enriched again: %s", id, message)
	}
}
