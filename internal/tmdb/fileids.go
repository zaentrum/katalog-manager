package tmdb

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// An id a title's details file gives settles its match (change L.C11 of the
// specification, store/fileids.go): a TMDB id is the match, an IMDb or TheTVDB
// id is asked for, and such a title is never searched by its name. An id takes
// the place of a match only once TMDB has answered for it, and then together
// with the texts of what it names (swap). A match by hand is a person's: the
// files' ids have no say in it. With scan.sidecars off nothing of this
// happens.

type (
	// handMatch marks the context of a match by hand.
	handMatch struct{}
	// noName marks the context of a look-up of a title whose file gave an id.
	noName struct{}
	// swapKey carries, in a look-up's context, the *swap it is to put in place.
	swapKey struct{}
	// claimedKey carries, in a look-up's context, the *claimedBy it notes.
	claimedKey struct{}
)

// swap is a match the ids of a title's details files put in place of the one it
// has, once TMDB answered for it: it is written with the texts, in the one
// transaction (swapIn), and until then nothing of the old match goes.
type swap struct {
	from string            // the TMDB id the title has, "" for a match by its IMDb id alone
	to   int64             // the one the files' ids name
	ids  map[string]string // the files' ids that name it, its TMDB id among them

	done     bool   // it was put in place
	identity string // the title's, as it is followed, once it was
}

func swapOf(ctx context.Context) *swap {
	sw, _ := ctx.Value(swapKey{}).(*swap)
	return sw
}

// claimedBy is who gave the id a title's match was found by.
type claimedBy struct {
	tmdbID int64
	maker  string
}

// filed is what the ids of a title's details files ask of a look-up.
type filed struct {
	ctx  context.Context
	note string // what the title's step says of ids that changed nothing
	swap *swap
}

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

// heldTitle runs do in a transaction that holds the title id's row, and says
// whether the title is locked: it takes nothing from a file then.
func (s *Service) heldTitle(ctx context.Context, id string, do func(tx pgx.Tx, locked bool) error) error {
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

// followFiles takes the ids of the details files of the title id, of the type
// typ, before it is looked up, asking TMDB where only it can tell what they
// name. A status ends the look-up: what the files say, or TMDB, could not be
// read, and is asked again later.
func (s *Service) followFiles(ctx context.Context, id, typ string) (out filed, status, message string) {
	out.ctx = ctx
	if ctx.Value(handMatch{}) != nil {
		return out, "", ""
	}
	fail := func(msg string) (filed, string, string) {
		s.markStatus(ctx, id, "failed", &msg)
		return out, statusFailed, msg
	}
	on, err := s.filesRead(ctx)
	if err != nil {
		return fail("whether its details file is read could not be told: " + err.Error())
	}
	if !on {
		return out, "", ""
	}
	var records []store.SidecarFile
	var gave map[string]string
	var plan store.FileIDPlan
	var taken []store.TakenID
	if err := s.heldTitle(ctx, id, func(tx pgx.Tx, locked bool) (err error) {
		if records, err = s.sidecars.SidecarFilesOf(ctx, tx, id); err != nil {
			return err
		}
		gave, plan, taken = store.DetailsGive(records).IDs, store.FileIDPlan{}, nil
		switch {
		case locked || len(gave) == 0:
		case typ == "episode":
			taken, err = s.sidecars.GiveFileIDs(ctx, tx, id, typ, gave)
		case typ == "movie" || typ == "series":
			if plan, err = store.PlanFileIDs(ctx, tx, id, typ, gave); err != nil || plan.Held || plan.Ask || !plan.Matched {
				return err
			}
			taken, err = s.sidecars.KeepFileIDs(ctx, tx, id, typ, gave)
		}
		return err
	}); err != nil {
		return fail("the ids of its details file could not be kept: " + err.Error())
	}
	// A title whose file gives an id is never searched by its name. One whose
	// file went holds the id it gave, and is found, or not, by that.
	if len(gave) > 0 && !plan.Held {
		out.ctx = context.WithValue(ctx, noName{}, true)
	}
	out.note = takenNote(records, taken, plan.Matched)
	if !plan.Ask || !s.tmdb.enabled() {
		return out, "", ""
	}
	return s.askFiles(ctx, out, id, typ, records, gave, plan)
}

// askFiles asks TMDB what the ids gave of the files of a movie or a series
// name, before anything of the title changes. The IMDb and the TheTVDB id are
// asked first and count for more than a TMDB id that disagrees; one that names
// the match the title has confirms it. What TMDB names is the title's, in
// place of another match only with the look-up that writes its texts (swap).
// An id another title of the type has, one of another kind of title and one
// TMDB knows none of change nothing of a match.
func (s *Service) askFiles(ctx context.Context, out filed, id, typ string, records []store.SidecarFile,
	gave map[string]string, plan store.FileIDPlan) (filed, string, string) {
	fail := func(msg string) (filed, string, string) {
		s.markStatus(ctx, id, "failed", &msg)
		return out, statusFailed, msg
	}
	const notAsked = "TMDB could not be asked for the title of its details file's ids: "
	const notKept = "the ids of its details file could not be kept: "
	found := map[string]int64{}  // by source: the title of this kind the id names
	unknown := map[string]bool{} // the sources whose id names none at all
	otherKind := ""              // a source whose id names one of the other kind
	for _, src := range []string{"imdb", "tvdb"} {
		if gave[src] == "" {
			continue
		}
		n, other, err := s.tmdb.findOf(ctx, src, gave[src], typ)
		if err != nil {
			return fail(notAsked + err.Error())
		}
		switch {
		case n != 0:
			found[src] = n
		case !other:
			unknown[src] = true
		case otherKind == "":
			otherKind = src
		}
	}
	own, _ := strconv.ParseInt(gave["tmdb"], 10, 64)
	match, _ := strconv.ParseInt(plan.Match, 10, 64)
	// naming are the files' ids that name the title n.
	naming := func(n int64) map[string]string {
		ids := map[string]string{}
		for src, found := range found {
			if found == n {
				ids[src] = gave[src]
			}
		}
		if own == n {
			ids["tmdb"] = gave["tmdb"]
		}
		return ids
	}
	// besides adds to ids the files' ids TMDB knows nothing of: they speak
	// against none of the others, and are the title's with them.
	besides := func(ids map[string]string) map[string]string {
		for src := range unknown {
			ids[src] = gave[src]
		}
		return ids
	}
	var taken []store.TakenID
	// write gives ids to a title that has no match to keep, or, keep, to the
	// match it has.
	write := func(ids map[string]string, keep bool) error {
		return s.heldTitle(ctx, id, func(tx pgx.Tx, locked bool) (err error) {
			taken = nil
			switch {
			case locked:
			case keep:
				taken, err = s.sidecars.KeepFileIDs(ctx, tx, id, typ, ids)
			default:
				taken, err = s.sidecars.GiveFileIDs(ctx, tx, id, typ, ids)
			}
			return err
		})
	}
	if match != 0 && (found["imdb"] == match || found["tvdb"] == match) {
		if err := write(besides(naming(match)), true); err != nil {
			return fail(notKept + err.Error())
		}
		out.note = takenNote(records, taken, true)
		return out, "", ""
	}
	to := found["imdb"]
	if to == 0 {
		to = found["tvdb"]
	}
	if to == 0 && otherKind != "" {
		out.note = fmt.Sprintf("%s is a %s's, not a %s's; nothing changed", idOfFile(records, otherKind, gave[otherKind]),
			kindName(typ, true), kindName(typ, false))
		return out, "", ""
	}
	if to == 0 && own != 0 && own != match {
		// Only its TMDB id is left: it is taken by the title's kind. Where a
		// match would give way to it, TMDB is asked for it first; a title
		// without one asks as it is looked up.
		known := true
		if plan.Matched {
			var err error
			if known, err = s.tmdbHas(ctx, typ, own); err != nil {
				return fail(notAsked + err.Error())
			}
		}
		if known {
			to = own
		}
	}
	if to == 0 {
		if !plan.Matched {
			if err := write(gave, false); err != nil {
				return fail(notKept + err.Error())
			}
			out.note = takenNote(records, taken, false)
			return out, "", ""
		}
		var none []string
		for _, src := range []string{"imdb", "tvdb", "tmdb"} {
			if gave[src] != "" && (src != "tmdb" || own != match) {
				none = append(none, idOfFile(records, src, gave[src]))
			}
		}
		out.note = "TMDB knows no title of " + strings.Join(none, " or ") + "; the match stays"
		return out, "", ""
	}
	ids := naming(to)
	ids["tmdb"] = strconv.FormatInt(to, 10)
	besides(ids)
	// Another title's id is never this one's: where the one that names the
	// title is taken, nothing is, and one that only stands beside it is left.
	var named bool // by an id another title has
	for _, src := range []string{"tmdb", "imdb", "tvdb"} {
		if ids[src] == "" {
			continue
		}
		other, err := store.TakenByOther(ctx, s.pool, typ, id, src, ids[src])
		if err != nil {
			return fail(notKept + err.Error())
		}
		if other != "" {
			taken = append(taken, store.TakenID{Source: src, ID: ids[src], Item: other})
			named = named || !unknown[src]
			delete(ids, src)
		}
	}
	if named {
		out.note = takenNote(records, taken, plan.Matched)
		return out, "", ""
	}
	besideNote := takenNote(records, taken, plan.Matched)
	if plan.Matched {
		out.note = besideNote
		out.swap = &swap{from: plan.Match, to: to, ids: ids}
		out.ctx = context.WithValue(out.ctx, swapKey{}, out.swap)
		return out, "", ""
	}
	taken = nil
	if err := write(ids, false); err != nil {
		return fail(notKept + err.Error())
	}
	if out.note = takenNote(records, taken, false); out.note == "" {
		out.note = besideNote
	}
	return out, "", ""
}

// putSwap is swapIn where the texts of the match are written, through q, and
// reports whether the swap was put in place: the match's texts are written only
// then.
func (s *Service) putSwap(ctx context.Context, q writer, id, typ string, sw *swap, locked bool) bool {
	tx, ok := q.(pgx.Tx)
	if !ok {
		return false // nothing to write it with
	}
	put, err := s.swapIn(ctx, tx, id, typ, sw, locked)
	if err != nil {
		log.Printf("tmdb: the match of the details file of %s could not be written: %v", id, err)
	}
	sw.done = put
	return put
}

// swapIn puts the match of the title's files (sw) in place of its old one, in
// tx, where its texts are written and its row is held. It does not where
// someone else had a say meanwhile: the title was locked or matched by hand,
// got another match, or another title got one of the ids.
func (s *Service) swapIn(ctx context.Context, tx pgx.Tx, id, typ string, sw *swap, locked bool) (bool, error) {
	if locked {
		return false, nil
	}
	if err := store.LockIDs(ctx, tx, typ, sw.ids); err != nil {
		return false, err
	}
	plan, err := store.PlanFileIDs(ctx, tx, id, typ, sw.ids)
	if err != nil || plan.Held || plan.Match != sw.from {
		return false, err
	}
	for src, ext := range sw.ids {
		other, err := store.TakenByOther(ctx, tx, typ, id, src, ext)
		if err != nil || other != "" {
			return false, err
		}
	}
	if err := s.sidecars.ReplaceFileIDs(ctx, tx, id, typ, sw.ids); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `SELECT `+standingSQL+` FROM com_nalet_katalog_items i WHERE i.id = $1`, id).Scan(&sw.identity)
	return err == nil, err
}

// tmdbHas reports whether TMDB has a movie or a series (kind) of the id.
func (s *Service) tmdbHas(ctx context.Context, kind string, id int64) (bool, error) {
	var err error
	if kind == "movie" {
		_, err = s.tmdb.movie(ctx, id)
	} else {
		_, _, err = s.tmdb.tv(ctx, id)
	}
	if isNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

// kindName is what a title of the type typ is called in a step's message, or,
// other, one of the other kind.
func kindName(typ string, other bool) string {
	if (typ == "movie") != other {
		return "film"
	}
	return "series"
}

// idOfFile names the id of the source, as a step's message does: with the
// details file that gives it.
func idOfFile(records []store.SidecarFile, source, id string) string {
	name := map[string]string{"tmdb": "TMDB", "tmdb-episode": "TMDB", "imdb": "IMDb", "tvdb": "TheTVDB"}[source]
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b store.SidecarFile) int { return strings.Compare(a.Path, b.Path) })
	for _, f := range sorted {
		if got, ok := details.ID(source, f.Gave.IDs[strings.TrimSuffix(source, "-episode")]); f.Role == store.SidecarDetails && ok && got == id {
			return fmt.Sprintf("the %s id %s of %s", name, id, f.Path)
		}
	}
	return fmt.Sprintf("the %s id %s of its details file", name, id)
}

// takenNote is what a title's step says of ids of its files that other titles
// have; "" for none.
func takenNote(records []store.SidecarFile, taken []store.TakenID, matched bool) string {
	if len(taken) == 0 {
		return ""
	}
	said := make([]string, len(taken))
	for i, t := range taken {
		said[i] = fmt.Sprintf("%s is item %s's", idOfFile(records, t.Source, t.ID), t.Item)
	}
	if matched {
		return strings.Join(said, ", ") + "; the match stays"
	}
	return strings.Join(said, ", ") + "; it is not given to a second title"
}

// noteStep has the title's tmdb step say note, once a look-up is through.
func (s *Service) noteStep(ctx context.Context, id, note string) {
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET error = $2, modifiedat = now()
		WHERE item_id = $1 AND step = 'tmdb' AND status IN ('done', 'skipped')`, id, note); err != nil {
		log.Printf("tmdb: what became of the ids of the details file of %s could not be said: %v", id, err)
	}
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

// noteMaker notes who gave the id the title's match was found by, once the
// look-up is through: a match of no known maker takes no id of a file.
func (s *Service) noteMaker(ctx context.Context, id string, c *claimedBy) {
	if c.maker == "" {
		return
	}
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $3
		WHERE item_id = $1 AND source = 'tmdb' AND btrim(externalid) = $2::text AND setby IS NULL`,
		id, fmt.Sprint(c.tmdbID), c.maker); err != nil {
		log.Printf("tmdb: who the match of %s is by could not be kept: %v", id, err)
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

// fileIDsFoundNothing notes of a title that was looked up by its files' ids and
// not found that its IMDb and TheTVDB ids name no match.
func (s *Service) fileIDsFoundNothing(ctx context.Context, id string) {
	if !s.handedReady(ctx) {
		return
	}
	if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemexternalids SET setby = $2
		WHERE item_id = $1 AND source IN ('imdb', 'tvdb') AND setby = $3`, id, store.ByDetailsUnknown, store.ByDetails); err != nil {
		log.Printf("tmdb: that nothing is known of the ids of %s could not be kept: %v", id, err)
	}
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
	return s.filesIDsIn(ctx, s.pool, id)
}

// filesIDsIn is filesIDs read through q.
func (s *Service) filesIDsIn(ctx context.Context, q store.Querier, id string) (string, error) {
	if s.sidecars == nil {
		return "", nil
	}
	ready, err := s.sidecars.SidecarFilesReady(ctx, q)
	if err != nil || !ready {
		return "", err
	}
	records, err := s.sidecars.SidecarFilesOf(ctx, q, id)
	if err != nil {
		return "", err
	}
	if ids := store.DetailsGive(records).IDs; len(ids) > 0 {
		return fmt.Sprint(ids), nil // a map prints in the order of its keys
	}
	return "", nil
}
