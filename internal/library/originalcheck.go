package library

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The check of a kept original (change L.C33): its size and its quick hash,
// then the hash of the whole file, against the one its record has, or else the
// one the catalog keeps of it; where there is neither, the first check keeps it.
// What a check found is kept in the columns of its row, as a version's is. The
// record on the disk is left as it is.

// errRewritten says that the original was written while it was read.
var errRewritten = errors.New("the original was written while it was read")

// checkOriginal reads the original s, which lies at path, whole, the way hash
// reads it, itemDir its title's folder. It answers the hash of a whole one, or
// why it is not the file recorded; an error is of a read that failed
// (originalFailure).
func checkOriginal(ctx context.Context, itemDir string, s *Source, path string,
	hash func(context.Context, string) (string, int64, error)) (string, *Failure, error) {
	wrong := func(format string, args ...any) *Failure {
		return &Failure{Sentence: originalSentence(s, format, args...), How: HowHash, Broken: true}
	}
	fi, err := storage.Stat(path)
	if err != nil {
		return "", nil, err
	}
	if fi.Size() != s.SizeBytes {
		return "", wrong("has %d bytes, and its record says %d", fi.Size(), s.SizeBytes), nil
	}
	quick := func() (*Failure, error) {
		if s.QH1 == nil {
			return nil, nil
		}
		size, qh1, err := QH1(path)
		if err != nil {
			return nil, err
		}
		if size != s.SizeBytes || qh1 != *s.QH1 {
			return wrong("is not the file its record names"), nil
		}
		return nil, nil
	}
	if f, err := quick(); err != nil || f != nil {
		return "", f, err
	}
	want, err := RecordedSum(SourceDir(itemDir, s.ID))
	if err != nil {
		return "", nil, err
	}
	if want == "" {
		want = deref(s.KeptSHA256)
	}
	sum, size, err := hash(ctx, path)
	switch {
	case err != nil:
		return "", nil, err
	case want != "" && sum != want:
		return "", wrong("has the hash %s, and its record says %s", sum, want), nil
	case want == "":
		// nothing to hold it against: its hash is kept where it is still the file
		// recorded
		if f, err := quick(); err != nil || f != nil {
			return "", f, err
		}
		if size != s.SizeBytes {
			return "", nil, errRewritten
		}
	}
	return sum, nil, nil
}

// originalFailure is what err, of a check of the original s at path begun at
// since, says of it: a failure; or why it says nothing of it, its storage being
// away, or ctx having ended (away). untold is why it says nothing of the original
// though its storage is there, which holds titles: a folder on the way to it is
// empty, as a disk that is not mounted leaves one, or it lies there after all.
// The original alone waits then.
func originalFailure(ctx context.Context, cfg config.Config, since time.Time, s *Source, path string,
	err error) (f *Failure, untold, away string) {
	if ctx.Err() != nil {
		return nil, "", ctx.Err().Error()
	}
	if gone := storage.WasAway(ctx, since, path); gone != nil {
		return nil, "", gone.Error()
	}
	// the root it lies under, the one closest to it
	p := PathsOf(cfg).Holding(path)
	root := ""
	for _, r := range []string{p.Root, p.Arrivals, p.Extras, cfg.NFSRoot, cfg.Roots(false).Extras} {
		if Within(r, path) && len(filepath.Clean(r)) > len(root) {
			root = filepath.Clean(r)
		}
	}
	if root == "" {
		root = filepath.Dir(filepath.Dir(path))
	}
	if NotThere(err) {
		why := ""
		if gone := surelyNot(root, path, filepath.Dir(path)); gone != nil {
			why = gone.Error()
		} else if _, again := storage.Stat(path); !NotThere(again) {
			why = path + " is there, and a file of its check was missed"
		}
		if why == "" {
			return &Failure{Sentence: originalSentence(s, "is not there"), How: HowMissing, Broken: true}, "", ""
		}
		// the storage's own folder holds titles where it is there; a file that
		// lies outside it has the folder it lies under asked
		holds, unread := false, error(nil)
		if Within(p.Root, path) {
			holds, unread = holdsTitles(p.Root)
		} else {
			holds, unread = HoldsSome(root)
		}
		if unread != nil || !holds {
			return nil, "", why
		}
		return nil, why, ""
	}
	if holds, unread := HoldsSome(root); unread != nil {
		return nil, "", unread.Error()
	} else if !holds {
		return nil, "", root + " holds nothing: its volume is away"
	}
	return &Failure{Sentence: originalSentence(s, "can't be read: %v", err), How: HowUnread}, "", ""
}

// KeepOriginalFailure keeps that the original s, read by another than the
// second reading, its check ended at at, is not what is on record: said as
// format and args say it.
func KeepOriginalFailure(ctx context.Context, q Querier, s *Source, at time.Time, format string, args ...any) {
	keepSourceFailure(context.WithoutCancel(ctx), q, s, at, &Failure{
		Sentence: originalSentence(s, format, args...), How: HowHash, Broken: true})
}

// NoteOriginalCarried notes in tx that a move which began its reading at began
// found the original id as it is on record, with the hash sum.
func NoteOriginalCarried(ctx context.Context, q Querier, id string, began time.Time, sum string) error {
	_, err := q.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET wholeat = $2,
		keptsha256 = COALESCE(keptsha256, NULLIF($3, '')), failedat = NULL, failure = NULL, failedhow = NULL,
		retryat = NULL, checktries = 0 WHERE id = $1 AND (failedat IS NULL OR failedat < $2)`, id, began, sum)
	return err
}

// keepSourceFailure keeps the failure f of the original s, its check ended at
// at, under the conditions of a note: the same path and state, and the same size
// and quick hash on record. It answers the wait, and whether anything was kept.
func keepSourceFailure(ctx context.Context, q Querier, s *Source, at time.Time, f *Failure) (time.Duration, bool) {
	var tries int
	err := q.QueryRow(ctx, `UPDATE com_nalet_katalog_itemsources
		SET failedat = $6, failure = $7, failedhow = $8,
		    retryat = $6::timestamptz + LEAST($9::float8 * power(2, LEAST(checktries, 20)), $10::float8) * interval '1 second',
		    checktries = checktries + 1, modifiedat = now()
		WHERE id = $1 AND arrivalpath = $2 AND state = $3 AND sizebytes = $4 AND qh1 IS NOT DISTINCT FROM $5
		RETURNING checktries`, s.ID, s.ArrivalPath, s.State, s.SizeBytes, s.QH1, at, f.Sentence, f.How,
		VerifyNewBackoff.Seconds(), VerifyNewBackoffMax.Seconds()).Scan(&tries)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			log.Printf("library: that the check of original %s failed could not be kept: %v; %s", s.ID, err, f.Sentence)
		}
		return 0, false
	}
	return backoff(tries), true
}

// noteSourceWhole notes that a check of the original s, begun at began, found it
// whole and read sum: its failure is cleared, unless a check that ran later
// failed, and the catalog keeps the hash where it had none.
func noteSourceWhole(ctx context.Context, q Querier, s *Source, began time.Time, sum string) (bool, error) {
	tag, err := q.Exec(ctx, `UPDATE com_nalet_katalog_itemsources
		SET wholeat = $4, keptsha256 = COALESCE(keptsha256, NULLIF($5, '')), failedat = NULL, failure = NULL,
		    failedhow = NULL, retryat = NULL, checktries = 0, modifiedat = now()
		WHERE id = $1 AND arrivalpath = $2 AND state = $3 AND (failedat IS NULL OR failedat < $4)`,
		s.ID, s.ArrivalPath, s.State, began, sum)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// keepSourceWait keeps the wait of an original that is left without a result.
func keepSourceWait(ctx context.Context, q Querier, id string, at time.Time) (time.Duration, error) {
	var tries int
	err := q.QueryRow(ctx, `UPDATE com_nalet_katalog_itemsources
		SET retryat = $2::timestamptz + LEAST($3::float8 * power(2, LEAST(checktries, 20)), $4::float8) * interval '1 second',
		    checktries = checktries + 1, modifiedat = now()
		WHERE id = $1 AND state IN ('present', 'superseded')
		RETURNING checktries`, id, at, VerifyNewBackoff.Seconds(), VerifyNewBackoffMax.Seconds()).Scan(&tries)
	if errors.Is(err, pgx.ErrNoRows) {
		return backoff(1), nil
	}
	if err != nil {
		return 0, err
	}
	return backoff(tries), nil
}

// checkRetiring is the full reading of an original at path that has a failed
// check, which a retirement makes before it goes on: found whole, the failure
// is cleared; else it is kept anew, and the original stays.
func checkRetiring(ctx context.Context, q Querier, cfg config.Config, itemDir string, s *Source, path string,
	now func() time.Time) error {
	began, since := now(), time.Now()
	sum, f, err := checkOriginal(ctx, itemDir, s, path, SHA256FileContext)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		var untold, away string
		if errors.Is(err, errRewritten) {
			return &kept{"the original stays: " + err.Error()}
		}
		if f, untold, away = originalFailure(ctx, cfg, since, s, path, err); untold+away != "" {
			return &unanswered{msg: untold + away}
		}
	}
	if f != nil {
		keepSourceFailure(context.WithoutCancel(ctx), q, s, now(), f)
		return &kept{"the original stays: " + f.Sentence}
	}
	if _, err := noteSourceWhole(context.WithoutCancel(ctx), q, s, began, sum); err != nil {
		return err
	}
	return nil
}
