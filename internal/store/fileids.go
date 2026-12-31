package store

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The ids a title's details files give (change L.C11 of the specification)
// are the title's ids, marked ByDetails, and settle its match: enrichment
// takes a TMDB id as the match, asks TMDB which title has an IMDb or TheTVDB
// id, and never searches by name for such a title. An id that differs from the
// title's match replaces it only once TMDB has answered for it: until then
// nothing of the old match goes, and then its ids, its age rating, its film's
// series and its texts change together (ReplaceFileIDs, items.rematch). An id
// another title of the same type has is never written to a second one. Nothing
// is moved that an admin matched by hand, nor, of a movie or a series, a TMDB
// match of which the catalog does not know who made it, as one from before the
// mark (migration 073). It needs that migration. A title an admin describes by
// hand gets none (described.go).

// AskIDs is what PutDetails names, beside the fields lost, where the ids of
// the files ask for the title to be looked up again.
const AskIDs = "ids"

// FileIDPlan says what the ids of a movie's or a series' details files ask of
// it.
type FileIDPlan struct {
	// Held says that the title was matched or is described by hand, or nobody
	// knows who matched it: the ids are left out.
	Held bool
	// Ask says that only TMDB can tell what the ids name, before anything of
	// the title changes.
	Ask bool
	// Match is the title's TMDB id, "" for none and for one TMDB knows no
	// title of.
	Match string
	// Matched says that the title has a match, by a TMDB id or by an IMDb id
	// alone.
	Matched bool
}

// PlanFileIDs reads what the ids gave of its files ask of the movie or series
// itemID, of the type typ.
func PlanFileIDs(ctx context.Context, q Querier, itemID, typ string, gave map[string]string) (FileIDPlan, error) {
	var p FileIDPlan
	have, err := ExternalIDsSetBy(ctx, q, itemID)
	if err != nil {
		return p, err
	}
	if p.Held, err = heldIDs(ctx, q, itemID, have); err != nil || p.Held {
		return p, err
	}
	if m, ok := have["tmdb"]; ok && m.By != ByDetailsUnknown {
		p.Match = m.ID
	}
	imdb, ok := have["imdb"]
	p.Matched = p.Match != "" || ok && imdb.By != ByDetailsUnknown
	all := true
	for src, id := range gave {
		all = all && have[src].ID == id
	}
	switch {
	case all: // the title has them already
	case p.Match == "":
		p.Ask = true
	default:
		p.Ask = gave["tmdb"] != p.Match && !(gave["tmdb"] == "" && confirmedBy(have, gave))
	}
	return p, nil
}

// heldIDs reports whether the files' ids are left out of the title itemID that
// holds the ids have: one a person set, or a match nobody noted the maker of,
// as one from before the mark. That is its TMDB id, or, where it has none, its
// IMDb or TheTVDB id of a title whose name nothing says the origin of, as of
// every title nobody has changed since the mark: a person's words that found
// nothing leave such an id behind and no match. An episode's TMDB id has
// another source and is no match of its own: its series' is. A title described
// by hand holds what it has.
func heldIDs(ctx context.Context, q Querier, itemID string, have map[string]SetBy) (bool, error) {
	if described, err := DescribedByHand(ctx, q, itemID); err != nil || described {
		return described, err
	}
	for _, src := range []string{"tmdb", EpisodeSource("tmdb"), "imdb", "tvdb"} {
		if have[src].By == ByPerson {
			return true, nil
		}
	}
	if match, ok := have["tmdb"]; ok {
		return match.By == "", nil
	}
	if _, ok := have[EpisodeSource("tmdb")]; ok {
		return false, nil
	}
	unmarked := func(src string) bool { h, ok := have[src]; return ok && h.By == "" }
	if !unmarked("imdb") && !unmarked("tvdb") {
		return false, nil
	}
	var held bool
	err := q.QueryRow(ctx, `SELECT to_jsonb(i)->>'namedby' IS NULL FROM com_nalet_katalog_items i WHERE i.id = $1`,
		itemID).Scan(&held)
	return held, err
}

func ofDetails(by string) bool { return by == ByDetails || by == ByDetailsUnknown }

// otherID reports whether the title holds another id of src than gave names.
func otherID(have map[string]SetBy, gave map[string]string, src string) bool {
	h, ok := have[src]
	return ok && gave[src] != "" && h.ID != gave[src]
}

// confirmedBy reports whether the IMDb and TheTVDB ids of the files are those
// of the title's match, without asking: one is the same as an id the match
// came with, none is another. An id a file gave before confirms no match that
// did not come of the files.
func confirmedBy(have map[string]SetBy, gave map[string]string) bool {
	same := false
	for _, src := range []string{"imdb", "tvdb"} {
		if otherID(have, gave, src) {
			return false
		}
		if h, ok := have[src]; ok && gave[src] != "" {
			same = same || !ofDetails(h.By) || ofDetails(have["tmdb"].By)
		}
	}
	return same
}

// TakenID is an id of a title's details files that another title of its type,
// Item, has.
type TakenID struct{ Source, ID, Item string }

// LockIDs takes, in tx and until it ends, the lock of each of the ids for a
// title of the type typ. Whoever asks whether another title has an id and then
// writes it holds the id's lock, so that no two take one at once. The caller
// holds its title's row first, and waits for no other title's row after; the
// locks are taken in one order.
func LockIDs(ctx context.Context, tx pgx.Tx, typ string, ids ...map[string]string) error {
	var keys []string
	for _, of := range ids {
		for src, id := range of {
			// An episode's TMDB id is kept under another source, of one lock.
			keys = append(keys, typ+"/"+strings.TrimSuffix(src, "-episode")+"/"+id)
		}
	}
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('katalog-title-id/' || current_schema() || '/' || $1::text))`,
			key); err != nil {
			return err
		}
	}
	return nil
}

// TakenByOther answers a title of the type typ, other than itemID, that has
// the id ext of the source; "" for none.
func TakenByOther(ctx context.Context, q Querier, typ, itemID, source, ext string) (other string, err error) {
	err = q.QueryRow(ctx, `SELECT i.id FROM com_nalet_katalog_itemexternalids e
		JOIN com_nalet_katalog_items i ON i.id = e.item_id
		WHERE i.type = $1 AND i.id <> $2 AND e.source = $3 AND btrim(e.externalid) = $4
		ORDER BY i.createdat NULLS LAST, i.id LIMIT 1`, typ, itemID, source, ext).Scan(&other)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return other, err
}

// GiveFileIDs writes the ids gave of its files as those of a title without a
// match, or of an episode, in tx: each the files give takes the place of the
// one the title holds, and what the files gave before and give no more goes.
// It answers those another title has, which are not written. The caller holds
// the title's row, and leaves a locked title alone: it takes nothing from a
// file.
func (s *Store) GiveFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, gave map[string]string) ([]TakenID, error) {
	if ok, err := HandedOverReady(ctx, tx); err != nil || !ok {
		return nil, err
	}
	have, err := ExternalIDsSetBy(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	if held, err := heldIDs(ctx, tx, itemID, have); err != nil || held {
		return nil, err
	}
	own := "tmdb"
	given := maps.Clone(gave)
	if typ == "episode" {
		// Its TMDB id under the source the catalog keeps an episode's under.
		own = EpisodeSource("tmdb")
		if id, ok := given["tmdb"]; ok {
			delete(given, "tmdb")
			given[own] = id
		}
	}
	return giveFileIDs(ctx, tx, itemID, typ, have, given, own, "imdb", "tvdb")
}

// KeepFileIDs keeps the match of a movie or a series the ids of its files
// name, in tx: an id the title has is noted as the files', one of a source it
// has none of is added, and another id than it has stays out. It answers those
// another title has, which are not added.
func (s *Store) KeepFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, gave map[string]string) ([]TakenID, error) {
	have, err := ExternalIDsSetBy(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	if held, err := heldIDs(ctx, tx, itemID, have); err != nil || held {
		return nil, err
	}
	given := maps.Clone(gave)
	for src := range gave {
		if otherID(have, gave, src) {
			delete(given, src)
		}
	}
	// The match the files' ids name is theirs too: a hand-over moves it no
	// more than one they name by its TMDB id. An id TMDB knows none of names
	// none.
	names := false
	for src := range given {
		names = names || have[src].By != ByDetailsUnknown
	}
	if m, ok := have["tmdb"]; ok && m.By != ByDetailsUnknown && names {
		given["tmdb"] = m.ID
	}
	return giveFileIDs(ctx, tx, itemID, typ, have, given)
}

// ReplaceFileIDs makes ids, those of its files TMDB answered for, the title's
// in place of those of its old match, in tx. The next look-up, or the one that
// is writing, replaces what the old match left: the title is noted as matched
// again (items.rematch), its age rating goes at once, it was another title's,
// and a film's series of films is that of the film it was.
func (s *Store) ReplaceFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, ids map[string]string) error {
	for _, src := range []string{"tmdb", "imdb", "tvdb"} {
		if err := dropID(ctx, tx, itemID, src); err != nil {
			return err
		}
		if ext := ids[src]; ext != "" {
			if err := insertFileID(ctx, tx, itemID, src, ext); err != nil {
				return err
			}
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET rematch = true, modifiedat = now() WHERE id = $1`, itemID); err != nil {
		return err
	}
	if err := s.DropRating(ctx, tx, itemID); err != nil {
		return err
	}
	if typ != "movie" {
		return nil
	}
	// A film keeps its series of films until TMDB says what it belongs to now.
	return noteOtherFilm(ctx, tx, itemID)
}

// giveFileIDs writes the ids given as the title's, marked as the files', and
// removes those of the sources drop that the files gave before and give no
// more. It answers those another title of the type has: they are not written.
func giveFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, have map[string]SetBy, given map[string]string,
	drop ...string) (taken []TakenID, err error) {
	// The locks of those it does not hold, before any is asked about.
	fresh := maps.Clone(given)
	maps.DeleteFunc(fresh, func(src, ext string) bool { h, ok := have[src]; return ok && h.ID == ext })
	if err := LockIDs(ctx, tx, typ, fresh); err != nil {
		return nil, err
	}
	for _, src := range slices.Sorted(maps.Keys(given)) {
		ext := given[src]
		h, ok := have[src]
		switch {
		case ok && h.ID == ext && ofDetails(h.By):
		case ok && h.ID == ext:
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $3
				WHERE item_id = $1 AND lower(btrim(source)) = $2`, itemID, src, ByDetails); err != nil {
				return taken, err
			}
		default:
			other, err := TakenByOther(ctx, tx, typ, itemID, src, ext)
			if err != nil {
				return taken, err
			}
			if other != "" {
				taken = append(taken, TakenID{Source: src, ID: ext, Item: other})
				continue
			}
			if err := dropID(ctx, tx, itemID, src); err != nil {
				return taken, err
			}
			if err := insertFileID(ctx, tx, itemID, src, ext); err != nil {
				return taken, err
			}
		}
	}
	for _, src := range drop {
		if _, gives := given[src]; !gives && ofDetails(have[src].By) {
			if err := dropID(ctx, tx, itemID, src); err != nil {
				return taken, err
			}
		}
	}
	return taken, nil
}

func dropID(ctx context.Context, tx pgx.Tx, itemID, source string) error {
	_, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemexternalids WHERE item_id = $1 AND lower(btrim(source)) = $2`,
		itemID, source)
	return err
}

func insertFileID(ctx context.Context, tx pgx.Tx, itemID, source, ext string) error {
	_, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid, setby)
		VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4)`, itemID, source, ext, ByDetails)
	return err
}

// lookUpByIDs takes the ids gave of its files for the item, in tx, as far as
// the catalog itself can tell what they are: an episode's are its own, and of
// a match they name they are noted as the files'. Where TMDB has to be asked,
// nothing of a movie or a series changes here: where one was looked up
// already, its tmdb step waits again, as one that was sent again, so that a
// look-up that does not happen now is taken for failed and tried again, and
// the answer says so. One not looked up yet is looked up by them when it is.
func (s *Store) lookUpByIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, gave map[string]string) (bool, error) {
	if len(gave) == 0 || typ != "movie" && typ != "series" && typ != "episode" {
		return false, nil
	}
	if ok, err := HandedOverReady(ctx, tx); err != nil || !ok {
		return false, err
	}
	if typ == "episode" {
		_, err := s.GiveFileIDs(ctx, tx, itemID, typ, gave)
		return false, err
	}
	plan, err := PlanFileIDs(ctx, tx, itemID, typ, gave)
	if err != nil || plan.Held {
		return false, err
	}
	if !plan.Ask {
		if plan.Matched {
			_, err = s.KeepFileIDs(ctx, tx, itemID, typ, gave)
		}
		return false, err
	}
	// Without migration 033 nothing reaps a step, and it only waits.
	retries, err := stepRetriesReady(ctx, tx)
	if err != nil {
		return false, err
	}
	sent := ""
	if retries {
		sent = ", dispatchedat = now()"
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending', startedat = NULL,
			finishedat = NULL, error = NULL, modifiedat = now()`+sent+`
		WHERE item_id = $1 AND step = 'tmdb' AND status IN ('done', 'skipped', 'failed')`, itemID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
