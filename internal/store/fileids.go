package store

import (
	"context"
	"maps"
	"strconv"

	"github.com/jackc/pgx/v5"
)

// The ids a title's details files give (change L.C11 of the specification)
// are the title's ids, marked ByDetails, and settle its match: enrichment
// takes a TMDB id as the match, asks TMDB which title has an IMDb or TheTVDB
// id, and never searches by name for such a title. An id that differs from the
// title's match replaces it, and what the old match left is replaced
// (items.rematch). Nothing is moved that an admin matched by hand, nor, of a
// movie or a series, a match of which the catalog does not know who made it,
// as one from before the mark (migration 073). It needs that migration.

// AskIDs is what PutDetails names, beside the fields lost, where the ids of
// the files ask for the title to be looked up again.
const AskIDs = "ids"

// FileIDs is what the ids of a title's details files did to it.
type FileIDs struct {
	// Changed says that ids of the title were written or removed.
	Changed bool
	// Ask says that only TMDB can tell whether the files' IMDb or TheTVDB id
	// names the title's match (AnsweredFileIDs).
	Ask bool
	// Held says that the ids are left out: the title was matched by hand, or
	// nobody knows by whom.
	Held bool
}

// heldIDs reports whether the files' ids are left out of a title of the type
// typ that holds the ids have. An episode is matched through its series, so
// an id of unknown origin holds no match there.
func heldIDs(typ string, have map[string]SetBy) bool {
	for _, src := range []string{"tmdb", EpisodeSource("tmdb"), "imdb", "tvdb"} {
		if v, ok := have[src]; ok && (v.By == ByPerson || v.By == "" && typ != "episode") {
			return true
		}
	}
	return false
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

// FollowFileIDs gives the item of the type typ, in tx, the ids gave that its
// details files give. The caller holds the item's row, and leaves a locked
// title alone: it takes nothing from a file.
func (s *Store) FollowFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, gave map[string]string) (FileIDs, error) {
	var out FileIDs
	if len(gave) == 0 || typ != "movie" && typ != "series" && typ != "episode" {
		return out, nil
	}
	if ok, err := HandedOverReady(ctx, tx); err != nil || !ok {
		return out, err
	}
	have, err := ExternalIDsSetBy(ctx, tx, itemID)
	if err != nil {
		return out, err
	}
	if heldIDs(typ, have) {
		out.Held = true
		return out, nil
	}
	if typ == "episode" {
		// Its own ids, its TMDB id under the source the catalog keeps an
		// episode's under.
		given := maps.Clone(gave)
		if t, ok := given["tmdb"]; ok {
			delete(given, "tmdb")
			given[EpisodeSource("tmdb")] = t
		}
		out.Changed, err = giveFileIDs(ctx, tx, itemID, have, given, EpisodeSource("tmdb"), "imdb", "tvdb")
		return out, err
	}
	match, matched := have["tmdb"]
	switch {
	case matched && gave["tmdb"] != "" && match.ID != gave["tmdb"], !matched && otherID(have, gave, "imdb"):
		out.Changed = true
		return out, s.replaceByFileIDs(ctx, tx, itemID, typ, gave)
	case matched && gave["tmdb"] == "" && !confirmedBy(have, gave):
		out.Ask = true
		return out, nil
	}
	given := maps.Clone(gave)
	if matched && given["tmdb"] == "" {
		given["tmdb"] = match.ID // the match the files' ids name
	}
	out.Changed, err = giveFileIDs(ctx, tx, itemID, have, given, "imdb", "tvdb")
	return out, err
}

// AnsweredFileIDs is FollowFileIDs of a movie or a series once TMDB said
// which title of its kind has the IMDb or TheTVDB id of its files: tmdbID, 0
// when it knows none. Then the title's match goes only where the files name
// another IMDb id than it holds; else nothing tells that it is another's.
func (s *Store) AnsweredFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, gave map[string]string, tmdbID int64) error {
	have, err := ExternalIDsSetBy(ctx, tx, itemID)
	if err != nil || heldIDs(typ, have) {
		return err
	}
	match, matched := have["tmdb"]
	given := maps.Clone(gave)
	if tmdbID != 0 {
		given["tmdb"] = strconv.FormatInt(tmdbID, 10)
	}
	switch {
	case tmdbID != 0 && matched && match.ID != given["tmdb"], tmdbID == 0 && otherID(have, gave, "imdb"):
		return s.replaceByFileIDs(ctx, tx, itemID, typ, given)
	case tmdbID != 0:
		_, err = giveFileIDs(ctx, tx, itemID, have, given, "imdb", "tvdb")
	}
	return err
}

// giveFileIDs writes the ids given as the title's, marked as the files', and
// removes those of the sources drop that the files gave before and give no
// more. It reports whether an id was written or removed.
func giveFileIDs(ctx context.Context, tx pgx.Tx, itemID string, have map[string]SetBy, given map[string]string,
	drop ...string) (changed bool, err error) {
	for src, ext := range given {
		h, ok := have[src]
		switch {
		case ok && h.ID == ext && ofDetails(h.By):
		case ok && h.ID == ext:
			if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $3
				WHERE item_id = $1 AND lower(btrim(source)) = $2`, itemID, src, ByDetails); err != nil {
				return changed, err
			}
		default:
			changed = true
			if err := dropID(ctx, tx, itemID, src); err != nil {
				return changed, err
			}
			if err := insertFileID(ctx, tx, itemID, src, ext); err != nil {
				return changed, err
			}
		}
	}
	for _, src := range drop {
		if _, gives := given[src]; !gives && ofDetails(have[src].By) {
			changed = true
			if err := dropID(ctx, tx, itemID, src); err != nil {
				return changed, err
			}
		}
	}
	return changed, nil
}

// replaceByFileIDs makes given the title's ids in place of those of its old
// match, whose texts, genres, trailers and pictures the next look-up replaces.
// Its age rating goes at once: it was another title's.
func (s *Store) replaceByFileIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, given map[string]string) error {
	for _, src := range []string{"tmdb", "imdb", "tvdb"} {
		if err := dropID(ctx, tx, itemID, src); err != nil {
			return err
		}
		if ext := given[src]; ext != "" {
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
