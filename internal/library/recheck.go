package library

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/dblock"
)

// The titles' files read again (library.verify.again, change L.C33): each
// complete version and each original that is kept, once the last check that
// found it whole is older than the days of the setting, the longest unchecked
// first. A failed one is read again once its wait is over, before those that
// are due by age: what the catalog says of it names that time. A version never
// found whole is the verifier's own, at full speed, while library.verify.new
// is on; every other reading keeps the pace of reread.go.

// due is the next of the files to read again: a version or an original.
type due struct {
	version  *waiting
	original *Source
	at       time.Time // its last check, or when it is to be tried again
	failed   bool      // its last check failed
}

// due is what is to be read again now, nil where nothing is. It asks the
// database one row of each kind, the first of an index.
func (v *Verifier) due(ctx context.Context, q Querier, set Settings) (*due, error) {
	again := set.VerifyAgain > 0
	if !again && !set.VerifyNew {
		return nil, nil
	}
	now := v.now()
	skip := v.skipped(now)
	// a failed one whose wait is over
	neverWhole := ""
	if set.VerifyNew {
		neverWhole = " AND wholeat IS NOT NULL" // the others are the verifier's own
	}
	version, err := v.dueVersion(ctx, q, `failedat IS NOT NULL AND retryat <= $2`+neverWhole, `retryat`, skip, now)
	if err != nil {
		return nil, err
	}
	var original *due
	if again {
		if original, err = v.dueOriginal(ctx, q, `failedat IS NOT NULL AND retryat <= $2`, `retryat`, skip, now); err != nil {
			return nil, err
		}
	}
	if d := earlier(version, original); d != nil {
		d.failed = true
		return d, nil
	} else if !again {
		return nil, nil
	}
	// the longest unchecked of those whose last check is older than the setting
	older := now.AddDate(0, 0, -set.VerifyAgain)
	verified := ""
	if set.VerifyNew {
		verified = " AND verifiedat IS NOT NULL" // never verified is the verifier's own
	}
	const checkedVersion = `COALESCE(wholeat, completedat, createdat)`
	if version, err = v.dueVersion(ctx, q, `failedat IS NULL AND (retryat IS NULL OR retryat <= $2) AND `+
		checkedVersion+` <= $3`+verified, checkedVersion, skip, now, older); err != nil {
		return nil, err
	}
	const checkedOriginal = `COALESCE(wholeat, recordedat, createdat)`
	if original, err = v.dueOriginal(ctx, q, `failedat IS NULL AND (retryat IS NULL OR retryat <= $2) AND `+
		checkedOriginal+` <= $3`, checkedOriginal, skip, now, older); err != nil {
		return nil, err
	}
	return earlier(version, original), nil
}

// earlier is the one of a and b that waits longer.
func earlier(a, b *due) *due {
	switch {
	case a == nil:
		return b
	case b == nil || !b.at.Before(a.at):
		return a
	}
	return b
}

// dueVersion is the first complete version of those cond names, by order.
func (v *Verifier) dueVersion(ctx context.Context, q Querier, cond, order string, args ...any) (*due, error) {
	d := &due{version: &waiting{}}
	w := d.version
	err := q.QueryRow(ctx, `SELECT id, item_id, dir, packageid, `+order+` FROM com_nalet_katalog_itemversions
		WHERE state = 'complete' AND dir IS NOT NULL AND packageid IS NOT NULL AND `+cond+`
		  AND NOT (id = ANY($1::text[])) AND `+PathsOf(v.cfg).TitleThere(ctx, "item_id")+`
		ORDER BY `+order+`, id LIMIT 1`, args...).Scan(&w.id, &w.itemID, &w.dir, &w.packageID, &d.at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return d, nil
}

// dueOriginal is the first original that is kept of those cond names, by order.
func (v *Verifier) dueOriginal(ctx context.Context, q Querier, cond, order string, args ...any) (*due, error) {
	var id string
	d := &due{}
	err := q.QueryRow(ctx, `SELECT id, `+order+` FROM com_nalet_katalog_itemsources
		WHERE state IN ('present', 'superseded') AND arrivalpath IS NOT NULL AND `+cond+`
		  AND NOT (id = ANY($1::text[])) AND `+PathsOf(v.cfg).TitleThere(ctx, "item_id")+`
		ORDER BY `+order+`, id LIMIT 1`, args...).Scan(&id, &d.at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if d.original, err = SourceByID(ctx, q, id); err != nil || d.original == nil {
		return nil, err
	}
	return d, nil
}

// reread reads d again, to the pace of a second reading, and notes what it
// found. An error is the catalog's, errRest or errStop; ctx ending stops it.
func (v *Verifier) reread(ctx context.Context, conn *dblock.Conn, d *due, rep *VerifyReport) error {
	q := conn.Q()
	r := &reading{v: v, conn: conn, rep: rep}
	if w := d.version; w != nil {
		// library.verify.new alone has a failed one read again, and no other
		r.wanted = func(s Settings) bool { return s.VerifyAgain > 0 || s.VerifyNew && d.failed }
		r.same = func(ctx context.Context) (same bool, err error) {
			err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions
				WHERE id = $1 AND state = 'complete' AND dir = $2 AND packageid = $3)`, w.id, w.dir, w.packageID).Scan(&same)
			return same, err
		}
		return v.verifyAs(ctx, q, *w, rep, r)
	}
	return v.rereadOriginal(ctx, q, r, d.original)
}

// rereadOriginal reads the original s again.
func (v *Verifier) rereadOriginal(ctx context.Context, q Querier, r *reading, s *Source) error {
	rep := r.rep
	wait := func(why string) error {
		d, err := keepSourceWait(context.WithoutCancel(ctx), q, s.ID, v.now())
		if err != nil {
			v.later(s.ID, v.leftOriginal(s, rep), why)
			return err
		}
		v.leftOriginal(s, rep)(d, why)
		return nil
	}
	pl, err := PlaceOf(ctx, q, s.ItemID)
	var unplaced *Unplaced
	if errors.Is(err, ErrNoItem) || errors.As(err, &unplaced) {
		return wait("where its title lies can't be told: " + err.Error())
	} else if err != nil {
		return err
	}
	r.wanted = func(set Settings) bool { return set.VerifyAgain > 0 }
	r.same = func(ctx context.Context) (same bool, err error) {
		err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources
			WHERE id = $1 AND arrivalpath = $2 AND state = $3)`, s.ID, s.ArrivalPath, s.State).Scan(&same)
		return same, err
	}
	began := v.now()
	r.since = time.Now()
	p := PathsOf(v.cfg)
	sum, f, err := checkOriginal(ctx, p.ItemDir(pl), s, deref(s.ArrivalPath), r.hash)
	switch {
	case r.stopped != nil && errors.Is(r.stopped, errMoved):
		rep.Changed++
		log.Printf("library: the verifier stopped reading original %s of %s: %v", s.ID, s.ItemID, errMoved)
		return nil
	case r.stopped != nil:
		return r.stopped
	case ctx.Err() != nil:
		return nil
	case errors.Is(err, errRewritten):
		return wait(err.Error())
	case err != nil:
		var untold, away string
		if f, untold, away = originalFailure(ctx, v.cfg, r.since, s, deref(s.ArrivalPath), err); away != "" {
			log.Printf("library: the verifier left original %s of %s, without a result: %s", s.ID, s.ItemID, away)
			return errRest
		}
		if untold != "" {
			return wait(untold) // it holds up no other
		}
		if f.How == HowMissing && s.State == SourceSuperseded {
			return wait("the superseded original is not there")
		}
	}
	note := context.WithoutCancel(ctx)
	if f != nil {
		if d, kept := keepSourceFailure(note, q, s, v.now(), f); kept {
			v.leftOriginal(s, rep)(d, f.Sentence)
			return nil
		}
		same, err := r.same(note)
		switch {
		case err != nil:
			v.later(s.ID, v.leftOriginal(s, rep), "its row can't be read again: "+f.Sentence)
			return err
		case !same:
			rep.Changed++
			log.Printf("library: the verifier kept nothing of original %s of %s: %v", s.ID, s.ItemID, errMoved)
		default:
			// else it would be read again at once, and again
			v.later(s.ID, v.leftOriginal(s, rep), "its row can't be written: "+f.Sentence)
		}
		return nil
	}
	noted, err := noteSourceWhole(note, q, s, began, sum)
	if err != nil {
		v.later(s.ID, v.leftOriginal(s, rep), "its note could not be written: "+err.Error())
		return err
	}
	if !noted {
		rep.Changed++
		log.Printf("library: the verifier did not note original %s of %s: the catalog changed it while it was read", s.ID, s.ItemID)
		return nil
	}
	delete(v.left, s.ID)
	rep.Originals++
	rep.Bytes += s.SizeBytes
	log.Printf("library: the verifier found original %s of %s whole: %d bytes, in %s", s.ID, s.ItemID, s.SizeBytes,
		v.now().Sub(began).Round(time.Second))
	return nil
}

// leftOriginal says of an original that it is left, and when it is read again.
func (v *Verifier) leftOriginal(s *Source, rep *VerifyReport) func(time.Duration, string) {
	return func(wait time.Duration, why string) {
		rep.Left++
		log.Printf("library: the verifier left original %s of %s unchecked, to try again in %s: %s", s.ID, s.ItemID,
			DurationText(wait), why)
	}
}

// originalFailed reports whether the last check of the original id failed, as q
// reads the catalog now.
func originalFailed(ctx context.Context, q Querier, id string) (bool, error) {
	s, err := SourceByID(ctx, q, id)
	if err != nil || s == nil {
		return false, err
	}
	return s.FailedAt != nil, nil
}

// originalSentence is the sentence of a failed check of the original s.
func originalSentence(s *Source, format string, args ...any) string {
	return "the original " + deref(s.ArrivalPath) + " " + fmt.Sprintf(format, args...)
}
