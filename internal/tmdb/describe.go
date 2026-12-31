package tmdb

// A title an admin describes by hand (change K.C8): no look-up, no id of a file
// and no hand-over matches it, and its match goes, wholly, as it goes for a new
// one that lacks everything (whole.go). A match by hand ends it.

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/scanner"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// describedByHand is what the tmdb step of such a title says.
const describedByHand = "described by hand"

var errDescribed = errors.New("the title is described by hand")

// refusedType refuses what is asked of an item that has no match of its own.
func refusedType(id string) error {
	return graph.Refused(http.StatusBadRequest, "MOVIE_OR_SERIES_ONLY",
		"%s is no movie and no series: an episode is matched and described with its series", id)
}

func refusedMissing(id string) error {
	return graph.Refused(http.StatusNotFound, "NOT_FOUND", "there is no item %s", id)
}

// leftDescribed reports whether the title is described by hand; its tmdb step
// says so then, whatever wrote it last.
func (s *Service) leftDescribed(ctx context.Context, id string) (left bool, err error) {
	if left, err = store.DescribedByHand(ctx, s.pool, id); err != nil || !left {
		return left, err
	}
	err = store.Again(func() error {
		return s.steps.InTx(ctx, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR UPDATE`, id); err != nil {
				return err
			}
			var said bool
			if left, err = store.DescribedByHand(ctx, tx, id); err != nil || !left {
				return err
			}
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
				WHERE item_id = $1 AND step = 'tmdb' AND status = $2)`, id, processing.StatusNotApplicable).Scan(&said); err != nil || said {
				return err
			}
			return s.stepDescribed(ctx, tx, id)
		})
	})
	return left, err
}

// stepDescribed has the title's tmdb step not apply. That is no end of it: no
// fact is sent of it.
func (s *Service) stepDescribed(ctx context.Context, tx pgx.Tx, id string) error {
	note := describedByHand
	return s.steps.ReportIn(ctx, tx, id, "tmdb", processing.Report{Status: processing.StatusNotApplicable, Details: &note, NoEnd: true})
}

// DescribeByHand has an admin describe the movie or series id by hand, or no
// more. On, its match goes with all it gave: what a person wrote, what a details
// file gives and what the video holds stay, and the title is called as its file
// says. Off, it is without a match, and the sweep looks it up. What is so already
// changes nothing. seen is what they saw of the match (store.MatchCheck.Seen), nil
// for one who says nothing of it: of a title that changed since nothing is written.
func (s *Service) DescribeByHand(ctx context.Context, id string, on bool, seen *string) error {
	typ, _, _, found, err := s.loadItem(ctx, id)
	if err != nil {
		return err
	}
	if !found {
		return refusedMissing(id)
	}
	if typ != "movie" && typ != "series" {
		return refusedType(id)
	}
	if !s.wholeReady(ctx) {
		return errors.New("the migrations of the matches (090, 092, 093) are not all applied")
	}
	m := &newMatch{id: id, typ: typ, hand: true, movie: &tmdbMovie{}, files: s.filesOn(ctx), ask: store.MatchAsk{Seen: seen}}
	if err := s.refusesNow(ctx, id, typ, m.ask); err != nil {
		return err
	}
	if on {
		s.settleUnder(ctx, m)
	}
	ctx = calledBy(ctx)
	if err := store.Again(func() error {
		return s.steps.InTx(ctx, func(tx pgx.Tx) error { return s.describeIn(ctx, tx, m, on) })
	}); errors.Is(err, errNoTitle) {
		return refusedMissing(id)
	} else if err != nil {
		return err
	}
	s.settleSeriesOf(context.WithoutCancel(ctx), m)
	return nil
}

func (s *Service) describeIn(ctx context.Context, tx pgx.Tx, m *newMatch, on bool) error {
	m.left = ""
	if !m.ask.None() {
		if _, _, err := askedIn(ctx, tx, m); err != nil {
			return err
		}
	}
	keep, gone, err := s.heldAs(ctx, tx, m)
	if err != nil {
		return err
	}
	is, err := store.DescribedByHand(ctx, tx, m.id)
	if err != nil || is == on {
		return err
	}
	if !on {
		if err := s.steps.UpsertIn(ctx, tx, m.id, "tmdb", processing.StatusPending, nil, nil); err != nil {
			return err
		}
		return store.SetDescribed(ctx, tx, m.id, false)
	}
	matched := false
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = $1
				AND (e.source = 'tmdb' OR e.source = 'imdb' AND COALESCE(e.setby, '') IN ('', 'file', 'person')))
			OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p WHERE p.item_id = $1 AND p.step = 'tmdb' AND p.status = 'done')`,
		m.id).Scan(&matched); err != nil {
		return err
	}
	if matched {
		if err := s.takeMatchIn(ctx, tx, m, keep, gone); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET rematch = false, modifiedat = clock_timestamp() WHERE id = $1`,
		m.id); err != nil {
		return err
	}
	if err := s.stepDescribed(ctx, tx, m.id); err != nil {
		return err
	}
	// The row of the match last, and nothing but it from here on.
	if err := store.CountMatch(ctx, tx); err != nil {
		return err
	}
	if err := store.LoseMatch(ctx, tx, m.id); err != nil {
		return err
	}
	if _, err := store.NoteMatchDue(ctx, tx, m.id, nil, false); err != nil {
		return err
	}
	return store.SetDescribed(ctx, tx, m.id, true)
}

// takeMatchIn takes the title's match from it in tx, which holds it: its rating,
// its ids, its texts and what was fetched for it, as one that has none of them
// would (putMatchIn).
func (s *Service) takeMatchIn(ctx context.Context, tx pgx.Tx, m *newMatch, keep keeps, gone bool) error {
	if err := s.whole.DropRating(ctx, tx, m.id); err != nil {
		return err
	}
	var err error
	if m.typ == "movie" {
		if m.left, err = store.LeaveFilmSeriesIn(ctx, tx, m.id, ""); err != nil {
			return err
		}
	}
	if err := s.putIDs(ctx, tx, m); err != nil {
		return err
	}
	if err := s.nameByFile(ctx, tx, m, keep); err != nil {
		return err
	}
	if err := s.takeAwayIn(ctx, tx, m, keep, gone); err != nil {
		return err
	}
	return library.LookMarksUp(ctx, tx, s.steps.Legacy(), m.id)
}

// nameByFile gives the title the name and the year its file's name says, in the
// place of the match's; one no file names keeps the name it has.
func (s *Service) nameByFile(ctx context.Context, tx pgx.Tx, m *newMatch, keep keeps) error {
	name, err := scanner.NameFieldsOf(ctx, tx, m.id, s.cfg.NFSRoot)
	if err != nil {
		return err
	}
	name.Title = clip(strings.TrimSpace(name.Title), 255)
	var titled, dated bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(fieldsources->>'`+details.Title+`' = $2, false), COALESCE(fieldsources->>'`+details.Year+`' = $2, false)
		FROM com_nalet_katalog_items WHERE id = $1`, m.id, string(store.SourceEnrichment)).Scan(&titled, &dated); err != nil {
		return err
	}
	now := map[string]store.FieldSource{}
	if titled && !keep.title && name.Title != "" {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET title = $2 WHERE id = $1`, m.id, name.Title); err != nil {
			return err
		}
		now[details.Title] = store.SourceFileName
		if !keep.sorttitle {
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET sorttitle = $2 WHERE id = $1`, m.id, strings.ToLower(name.Title)); err != nil {
				return err
			}
			now[store.HandSortTitle] = store.SourceFileName
		}
	}
	if dated && !keep.year {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET year = $2 WHERE id = $1`, m.id, name.Year); err != nil {
			return err
		}
		now[details.Year] = store.SourceFileName
	}
	if err := store.NoteFieldSources(ctx, tx, m.id, now); err != nil {
		return err
	}
	if !keep.names || name.Title == "" {
		return nil
	}
	// What it is called once no details file names it.
	var year *int
	if name.Year != nil {
		y := int(*name.Year)
		year = &y
	}
	return store.KeepWholeMatchName(ctx, tx, m.id, name.Title, strings.ToLower(name.Title), year)
}
