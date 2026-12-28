package library

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// An original held only because a package of its title doesn't say numbers of
// its own (startMs, pictures, cues) is asked again once the packages of its
// title are not those it was held against: the packager may fill them into a
// finished package, which changes its package.json and with it its .complete.
// Asking again only has the retire job look at the original as at any other;
// whether it goes is the deletion check's word, as ever. A hold for anything
// else is left as it is.

// notForNumbers is what a hold notes whose reason is not missing numbers alone:
// no change of a package asks it again. A hold from before the note (null) is
// taken for one only where the gate says so now (classify).
const notForNumbers = "-"

// packagesMark is the hash of the .complete files of the versions of the item
// folder itemDir, each of which holds the hash of its package.json: an error
// where one can't be read, which tells nothing of a change.
func packagesMark(itemDir string) (string, error) {
	dir := filepath.Join(itemDir, "versions")
	entries, err := storage.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var all strings.Builder
	for _, e := range entries { // by name
		b, err := storage.ReadFile(filepath.Join(dir, e.Name(), CompleteFile))
		if errors.Is(err, os.ErrNotExist) {
			b = nil
		} else if err != nil {
			return "", err
		}
		fmt.Fprintf(&all, "%s %s\n", e.Name(), hex.EncodeToString(b))
	}
	return SHA256([]byte(all.String())), nil
}

// noteHeld notes, of the original sourceID just held, mark: the packages it was
// held against for their missing numbers (taken before they were read: a change
// since is one), "" where that can't be told, or notForNumbers. Without
// migration 078 nothing is noted.
func (r *Retirer) noteHeld(ctx context.Context, sourceID, mark string) error {
	_, err := r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET holdpackages = NULLIF($2, '') WHERE id = $1`,
		sourceID, mark)
	if isUndefinedColumn(err) {
		return nil
	}
	return err
}

// holdMark is what the hold of rt notes.
func (rt *retirement) holdMark() string {
	if rt.numbers {
		return rt.mark
	}
	return notForNumbers
}

// lacking reports whether the key of the deletion check, saying why, is a number
// the package doesn't say: one the packager fills in.
func lacking(key, why string) bool {
	return (key == "pictures" || key == "soundStart" || strings.HasPrefix(key, "subtitleCues:")) &&
		strings.Contains(why, "does not say")
}

// numbersMissing reports whether the deletion check of g needs a number its
// package doesn't say.
func numbersMissing(g Gate) bool {
	for key, why := range g.Contract() {
		if lacking(key, why) {
			return true
		}
	}
	return false
}

// heldForNumbers reports whether all that keeps the original of g is numbers
// its package doesn't say: anything else beside them, or a doubt, is no.
func heldForNumbers(g Gate) bool {
	if !numbersMissing(g) || g.Scan != "" || g.Captions != "" {
		return false
	}
	held := g.Contract()
	for key, why := range held {
		isNumber := key == "pictures" || key == "soundStart" || strings.HasPrefix(key, "subtitleCues:")
		if isNumber && !lacking(key, why) || !isNumber && NeverAccepted(key) {
			return false
		}
	}
	for _, name := range g.Beyond() {
		if !lacking(name, held[name]) {
			return false
		}
	}
	return g.Unknown == "" || g.Unknown == contractKept(held, true)
}

// NumbersMissing reports whether the deletion gate of the version versionID of
// the item folder itemDir for the original s needs a number the package there
// doesn't say whatever a scan of the original finds, so that nothing lets it go
// before that is filled in: where its picture and sounds start, and how many
// pictures it has. How many cues a subtitle has is not one, as a scan may count
// no line in the original's. False where the gate can't be read. master says
// the version is made of another original.
func NumbersMissing(ctx context.Context, q Querier, itemDir, versionID string, s *Source, master bool) (bool, error) {
	facts, err := FactsOf(ctx, q, s)
	if err != nil {
		return false, err
	}
	facts.Master = master
	g, err := ReadGateWith(itemDir, versionID, facts, s.ID)
	if err != nil {
		return false, nil
	}
	held := g.Contract()
	return lacking("pictures", held["pictures"]) || lacking("soundStart", held["soundStart"]), nil
}

// heldOriginal is a source of a title the retire job holds an original of:
// present, its title's retire step held for the version version, or superseded
// ("").
type heldOriginal struct {
	id, item, version string
	mark, why         *string
}

// refilled has the originals held for missing numbers, whose title's packages
// changed since, looked at again: the hold of a present one names no check any
// more (dueSources), and so does that of a superseded one (supersededDue). Both
// say what they said until the job has looked. None without migration 078.
func (r *Retirer) refilled(ctx context.Context, p Paths) (int, error) {
	n := 0
	var errs []error
	for _, q := range []struct {
		sql  string
		args []any
	}{
		// every source of the version that a hold says something of
		{`SELECT s.id, s.item_id, v.id, s.holdpackages, s.error FROM com_nalet_katalog_itemsources s
			JOIN com_nalet_katalog_itemversions v ON v.item_id = s.item_id AND v.state = 'complete' AND s.id = ANY(v.sourceids)
			JOIN com_nalet_katalog_itemprocessingsteps h ON h.item_id = s.item_id AND h.step = 'retire' AND h.status = 'failed'
				AND h.details = $1::text || v.id || $2::text
			WHERE s.state = 'present' AND s.error IS NOT NULL ORDER BY s.item_id, s.id`, []any{heldFor, heldBy}},
		{`SELECT id, item_id, '', holdpackages, NULL::text FROM com_nalet_katalog_itemsources
			WHERE state = 'superseded' AND supersededhold IS NOT NULL AND supersededholdcheck IS NOT NULL
			  AND holdpackages IS NOT NULL AND holdpackages <> $1
			  AND supersededdecision IS DISTINCT FROM 'keep' ORDER BY item_id, id`, []any{notForNumbers}},
	} {
		rows, err := r.pool.Query(ctx, q.sql, q.args...)
		if isUndefinedColumn(err) {
			continue
		} else if err != nil {
			errs = append(errs, err)
			continue
		}
		var held []heldOriginal
		for rows.Next() {
			var h heldOriginal
			if err := rows.Scan(&h.id, &h.item, &h.version, &h.mark, &h.why); err != nil {
				errs = append(errs, err)
				break
			}
			held = append(held, h)
		}
		rows.Close()
		if err := rows.Err(); isUndefinedColumn(err) {
			continue
		} else if err != nil {
			errs = append(errs, err)
			continue
		}
		// a title's together: its retire step is one, and lets all of them go
		for len(held) > 0 && ctx.Err() == nil && dblock.Lost(ctx) == nil {
			i := 1
			for i < len(held) && held[i].item == held[0].item && held[0].version != "" {
				i++
			}
			of := held[:i]
			held = held[i:]
			// a title whose disk hangs holds up no other's
			key := "held:" + of[0].item
			if r.hangs(key) {
				continue
			}
			asked, err := within(ctx, r, key, r.patience(), func(ctx context.Context) (bool, error) {
				return r.askAgain(ctx, p, of)
			})
			if later := new(unanswered); errors.As(err, &later) || ctx.Err() != nil {
				return n, errors.Join(errs...)
			} else if err != nil {
				errs = append(errs, err)
			}
			if asked {
				n++
			}
		}
	}
	return n, errors.Join(errs...)
}

// askAgain has the held originals of one title looked at again where each of
// them was held for missing numbers and a package changed since one was.
func (r *Retirer) askAgain(ctx context.Context, p Paths, of []heldOriginal) (bool, error) {
	pl, err := PlaceOf(ctx, r.pool, of[0].item)
	if errors.Is(err, ErrNoItem) || notPlaced(err) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	itemDir := p.ItemDir(pl)
	mark, err := packagesMark(itemDir)
	if err != nil {
		return false, nil
	}
	all, changed := true, false
	for _, h := range of {
		switch {
		case h.mark == nil:
			all = false
			if err := r.classify(ctx, itemDir, mark, h); err != nil {
				return false, err
			}
		case *h.mark == notForNumbers:
			all = false
		case *h.mark != mark:
			changed = true
		}
	}
	if !all || !changed {
		return false, nil
	}
	h := of[0]
	if h.version != "" {
		_, err = r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = $2, modifiedat = now()
			WHERE item_id = $1 AND step = 'retire' AND status = 'failed' AND details = $3`,
			h.item, heldFor+h.version, HeldDetails(h.version))
	} else {
		_, err = r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET supersededholdcheck = NULL
			WHERE id = $1 AND state = 'superseded'`, h.id)
	}
	if err != nil {
		return false, err
	}
	log.Printf("library: original %s of item %s, held, is looked at again: its title's packages changed", h.id, h.item)
	return true, nil
}

// classify notes, of a present original held before holds noted their packages,
// whether it is held for missing numbers: where the gate says now that they
// alone keep it, in the very words of its hold. It asks nothing again.
func (r *Retirer) classify(ctx context.Context, itemDir, mark string, h heldOriginal) error {
	s, err := SourceByID(ctx, r.pool, h.id)
	if err != nil || s == nil {
		return err
	}
	facts, err := FactsOf(ctx, r.pool, s)
	if err != nil {
		return err
	}
	g, err := ReadGateWith(itemDir, h.version, facts, s.ID)
	if err != nil {
		return nil // told at a later pass
	}
	if !heldForNumbers(g) || h.why == nil || clip(heldWhyOf(g), 500) != *h.why {
		mark = notForNumbers
	}
	return r.noteHeld(ctx, s.ID, mark)
}
