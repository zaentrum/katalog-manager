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
)

// An original held for what a package lacks is asked again once the packages
// of its title are not those it was held against: the packager may fill the
// numbers a finished package doesn't say (startMs, pictures, cues) into it,
// which changes its package.json and with it its .complete. Asking again only
// has the retire job look at the original as at any other; whether it goes is
// the deletion check's word, as ever.

// packagesMark is the hash of the .complete files of the versions of the item
// folder itemDir, each of which holds the hash of its package.json: an error
// where one can't be read, which tells nothing of a change.
func packagesMark(itemDir string) (string, error) {
	dir := filepath.Join(itemDir, "versions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var all strings.Builder
	for _, e := range entries { // by name
		b, err := os.ReadFile(filepath.Join(dir, e.Name(), CompleteFile))
		if errors.Is(err, os.ErrNotExist) {
			b = nil
		} else if err != nil {
			return "", err
		}
		fmt.Fprintf(&all, "%s %s\n", e.Name(), hex.EncodeToString(b))
	}
	return SHA256([]byte(all.String())), nil
}

// noteHeld notes, of the original sourceID just held, the packages it was held
// against (mark, taken before they were read: a change since is one), "" where
// that can't be told: it is asked again once it can. Without migration 078
// nothing is noted.
func (r *Retirer) noteHeld(ctx context.Context, sourceID, mark string) error {
	_, err := r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET holdpackages = NULLIF($2, '') WHERE id = $1`,
		sourceID, mark)
	if isUndefinedColumn(err) {
		return nil
	}
	return err
}

// heldOriginal is an original the retire job holds: present, its title's
// retire step held for the version version, or superseded ("").
type heldOriginal struct {
	id, item, version string
	mark              *string
}

// refilled has the held originals whose title's packages changed since they
// were held looked at again: the hold of a present one names no check any more
// (dueSources), and so does that of a superseded one (supersededDue). Both say
// what they said until the job has looked. It answers how many they are; none
// without migration 078.
func (r *Retirer) refilled(ctx context.Context, p Paths) (int, error) {
	n := 0
	var errs []error
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`SELECT s.id, s.item_id, v.id, s.holdpackages FROM com_nalet_katalog_itemsources s
			JOIN com_nalet_katalog_itemversions v ON v.item_id = s.item_id AND v.state = 'complete' AND s.id = ANY(v.sourceids)
			JOIN com_nalet_katalog_itemprocessingsteps h ON h.item_id = s.item_id AND h.step = 'retire' AND h.status = 'failed'
				AND h.details = $1::text || v.id || $2::text
			WHERE s.state = 'present' ORDER BY s.id`, []any{heldFor, heldBy}},
		{`SELECT id, item_id, '', holdpackages FROM com_nalet_katalog_itemsources
			WHERE state = 'superseded' AND supersededhold IS NOT NULL AND supersededholdcheck IS NOT NULL
			  AND supersededdecision IS DISTINCT FROM 'keep' ORDER BY id`, nil},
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
			if err := rows.Scan(&h.id, &h.item, &h.version, &h.mark); err != nil {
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
		for _, h := range held {
			pl, err := PlaceOf(ctx, r.pool, h.item)
			if errors.Is(err, ErrNoItem) || notPlaced(err) {
				continue
			} else if err != nil {
				return n, err
			}
			mark, err := packagesMark(p.ItemDir(pl))
			if err != nil || h.mark != nil && *h.mark == mark {
				continue
			}
			if h.version != "" {
				_, err = r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET details = $2, modifiedat = now()
					WHERE item_id = $1 AND step = 'retire' AND status = 'failed' AND details = $3`,
					h.item, heldFor+h.version, HeldDetails(h.version))
			} else {
				_, err = r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET supersededholdcheck = NULL
					WHERE id = $1 AND state = 'superseded'`, h.id)
			}
			if err != nil {
				return n, err
			}
			n++
			log.Printf("library: original %s of item %s, held, is looked at again: its title's packages changed", h.id, h.item)
		}
	}
	return n, errors.Join(errs...)
}

// namesNumbers reports whether the deletion check keeps the original of g for
// a number the packager fills in.
func namesNumbers(g Gate) bool {
	for name := range g.Contract() {
		if name == "pictures" || name == "soundStart" || strings.HasPrefix(name, "subtitleCues:") {
			return true
		}
	}
	return false
}

// PackageLacksNumbers reports whether the package of the version folder dir is
// there and doesn't say a number of its own content that the packager fills
// in: where its top video rendition and each sound start, how many pictures
// that rendition has, and, with cues, how many cues a subtitle made of a stream
// has (a title's master made of another original is not asked for them). False
// of a package that can't be read: nothing is told by it.
func PackageLacksNumbers(dir string, cues bool) bool {
	pkg, err := readWritten(filepath.Join(dir, PackageFile), true)
	if err != nil {
		return false
	}
	top := topRendition(pkg)
	if _, ok := contractCount(pyGet(top, "pictures")); !ok {
		return true
	}
	if _, ok := contractWhole(pyGet(top, "startMs")); !ok {
		return true
	}
	for _, a := range soundRenditions(pkg) {
		if _, ok := contractWhole(pyGet(a, "startMs")); !ok {
			return true
		}
	}
	if !cues {
		return false
	}
	for _, s := range pyList(pyGet(pkg, "subtitles")) {
		if _, made := contractWhole(pyGet(pyDict(s), "sourceStreamIndex")); !made {
			continue
		}
		if _, ok := contractCount(pyGet(pyDict(s), "cues")); !ok {
			return true
		}
	}
	return false
}
