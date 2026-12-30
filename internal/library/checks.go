package library

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// What a failed check of a title's files leaves behind (migration 091). A
// check that found a version broken, or could not read one of its files while
// its storage was there, is kept beside the version (a kept original's is kept
// in its row, originalcheck.go): when, what did not hold, when it is read
// again, and how often it failed. Such a version counts as
// verified nowhere, and only a check of every file begun after that one ended
// verifies it again (the trigger checked_version). A check that could not be
// made, its storage away or the service ending, leaves nothing.

// Failure is why a version's check failed.
type Failure struct {
	// Sentence is what the log says.
	Sentence string
	// File is the file it names, under the version's folder; "" for none.
	File string
	// How is its kind (HowHash, ...); "" for another reason.
	How string
	// Broken says that the check found the files broken, which the fact
	// catalog.version.verified tells: not that it could not read one.
	Broken bool
}

// chainFailure is the sentence of a chain that does not hold as err says.
const chainFailure = "its chain does not hold: "

// FoundBroken reports whether err, of a check of a version's files, says that
// one is missing or is not what its chain says, or that there is one too many:
// what the check found, not that it could not be made (a read that failed).
func FoundBroken(err error) bool {
	var b *Broken
	return errors.As(err, &b) && (b.Cause == nil || NotThere(b.Cause))
}

// FailureOf is what err, of a check of the files of the version in the folder
// dir, begun at since, says of the version: a failure, or nil where it says
// nothing of it, its checksums pending. away says why the check counts for
// nothing at all: its storage being away, or ctx having ended. there says that
// a file the check missed is there while its storage is: the volume came back
// in between, or what lies there is no file of the version (a folder in its
// place, one reached by a link). The check says nothing of the version then,
// and nothing of its storage: the version alone waits.
//
// The storage is asked of its mark, then of the library's folder of the
// storage dir lies on, which holds movies/ or series/ where its volume is
// there, and, where a file is missing, of that file once more. The mark alone
// says nothing where the catalog has one storage.
func FailureOf(ctx context.Context, p Paths, dir string, since time.Time, err error) (f *Failure, there, away string) {
	if err == nil || errors.Is(err, ErrChecksumsPending) {
		return nil, "", ""
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err().Error()
	}
	if gone := storage.WasAway(ctx, since, dir); gone != nil {
		return nil, "", gone.Error()
	}
	root := p.Holding(dir).Root
	if holds, unread := holdsTitles(root); unread != nil {
		return nil, "", unread.Error()
	} else if !holds {
		return nil, "", "the library's folder " + root + " holds no titles: its volume is away"
	}
	f = &Failure{Sentence: chainFailure + err.Error(), How: HowUnread}
	var b *Broken
	if !errors.As(err, &b) {
		return f, "", ""
	}
	if b.Cause != nil && NotThere(b.Cause) {
		if _, again := storage.Stat(b.File); !NotThere(again) {
			return nil, b.File + " was missed, and something lies there", ""
		}
	}
	file := b.File
	if filepath.Base(file) == CompleteFile && b.How() == HowHash {
		// .complete names the hash of package.json
		file = filepath.Join(filepath.Dir(file), PackageFile)
	}
	if rel, rerr := filepath.Rel(dir, file); rerr == nil && rel != "." && !strings.HasPrefix(rel, "..") {
		f.File = filepath.ToSlash(rel)
	}
	f.How = b.How()
	f.Broken = FoundBroken(err)
	return f, "", ""
}

// AnotherPackage is the failure of a version whose chain c holds, and whose
// package.json is another package's than the one the catalog holds, pkg; nil
// where it is that one's, or where the catalog names none. The files may be
// whole: it is not the version the catalog knows. No fact is told of it.
func AnotherPackage(c *Chain, pkg *string) *Failure {
	if pkg == nil || str(c.Package, "packageId") == *pkg {
		return nil
	}
	return &Failure{File: PackageFile,
		Sentence: fmt.Sprintf("its package.json is package %q's, and the catalog holds package %s", str(c.Package, "packageId"), *pkg)}
}

// failedVersion reports whether the last check of the version id failed.
func failedVersion(ctx context.Context, q Querier, id string) (bool, error) {
	var failed bool
	err := q.QueryRow(ctx, `SELECT failedat IS NOT NULL FROM com_nalet_katalog_itemversions WHERE id = $1`, id).Scan(&failed)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return failed, err
}

// KeepFailure keeps the failure f of the version id beside it, its check ended
// at at: the version counts as verified no more, and the verifier reads it
// again after a wait that doubles each time (backoff). It writes under the
// conditions of a note: the version still complete, in the folder dir and of
// the package pkg ("": not asked), so that a version that moved or was replaced
// while it was read keeps no failure of what was read. Where f is one the fact
// tells, it is told in the same statement. It answers the wait, and whether
// anything was kept; a failure that can't be written the log says.
func KeepFailure(ctx context.Context, q Querier, id, dir, pkg string, at time.Time, f *Failure) (time.Duration, bool) {
	var tries int
	err := q.QueryRow(ctx, `UPDATE com_nalet_katalog_itemversions
		SET failedat = $4, failure = $5, failedfile = NULLIF($6, ''), failedhow = $7, failedfact = $8,
		    retryat = $4::timestamptz + LEAST($9::float8 * power(2, LEAST(checktries, 20)), $10::float8) * interval '1 second',
		    checktries = checktries + 1, verifiedat = NULL, verifiedlevel = NULL, modifiedat = now()
		WHERE id = $1 AND dir = $2 AND state = 'complete' AND ($3 = '' OR packageid = $3)
		RETURNING checktries`, id, dir, pkg, at, f.Sentence, f.File, f.How, f.Broken,
		VerifyNewBackoff.Seconds(), VerifyNewBackoffMax.Seconds()).Scan(&tries)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) && ctx.Err() == nil {
			log.Printf("library: that the check of version %s failed could not be kept: %v; %s", id, err, f.Sentence)
		}
		return 0, false
	}
	return backoff(tries), true
}

// KeepCheck is KeepFailure of what err, of a check of every file of the version
// id begun at since, says of it (FailureOf); nothing where it says nothing.
func KeepCheck(ctx context.Context, q Querier, p Paths, id, dir, pkg string, since, at time.Time, err error) {
	if f, _, _ := FailureOf(ctx, p, dir, since, err); f != nil {
		KeepFailure(ctx, q, id, dir, pkg, at, f)
	}
}

// KeptForCheck says why nothing of the title item may go for good: the check
// of its complete version, or of an original of it that is kept, failed, and
// none since found it whole. "" for no reason, which it is too of a title the
// catalog holds no more: what an admin removed goes. An episode another's file
// covers is that one's. It is asked right before each deletion for good (an
// original in the trash, the folder a move left, a superseded version, the
// package folder before the library), so that a failure kept since the
// deletion was listed keeps it all the same; an error keeps it too.
func KeptForCheck(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, item string) (string, error) {
	why, _, err := Failing(ctx, q, item)
	return why, err
}

// Failing is KeptForCheck, and the file that failed, "" where the check named
// none.
func Failing(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, item string) (why, file string, err error) {
	return failing(ctx, q, item, true, true)
}

// FailingRetried is Failing of the failed checks alone that are made again by
// themselves with the settings set: of a version by the verifier, of an original
// by the reading of the titles' files again, or by its retirement under way.
func FailingRetried(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, item string, set Settings) (why, file string, err error) {
	return failing(ctx, q, item, set.RetriesVersions(), set.RetriesOriginals())
}

// failing is Failing of its versions, where versions says so, and of its
// originals, where originals does; one being retired counts either way.
func failing(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, item string, versions, originals bool) (why, file string, err error) {
	var what, failure string
	err = q.QueryRow(ctx, `WITH title AS (SELECT COALESCE(to_jsonb(i)->>'coveredby', i.id) AS id
			FROM com_nalet_katalog_items i WHERE i.id = $1)
		SELECT 'version ' || v.id, COALESCE(v.failure, ''), COALESCE(v.dir || '/' || v.failedfile, v.dir, '')
			FROM title JOIN com_nalet_katalog_itemversions v ON v.item_id = title.id
			WHERE v.state = 'complete' AND v.failedat IS NOT NULL AND $2
		UNION ALL
		SELECT 'an original', COALESCE(s.failure, ''), COALESCE(s.arrivalpath, '')
			FROM title JOIN com_nalet_katalog_itemsources s ON s.item_id = title.id
			WHERE s.state IN ('present', 'superseded', 'retiring') AND s.failedat IS NOT NULL
			  AND ($3 OR s.state = 'retiring')
		LIMIT 1`, item, versions, originals).Scan(&what, &failure, &file)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", "", nil
	case err != nil:
		return "", "", fmt.Errorf("whether the title's files were found whole can't be asked: %w", err)
	}
	return "the last check of " + what + " of its title failed: " + failure, file, nil
}

// keepWait keeps the wait of the version id, which the verifier leaves without
// a failure at at: its checksums pending, a file that was there again, or its
// row changed while it was read. It answers the wait.
func keepWait(ctx context.Context, q Querier, id string, at time.Time) (time.Duration, error) {
	var tries int
	err := q.QueryRow(ctx, `UPDATE com_nalet_katalog_itemversions
		SET retryat = $2::timestamptz + LEAST($3::float8 * power(2, LEAST(checktries, 20)), $4::float8) * interval '1 second',
		    checktries = checktries + 1, modifiedat = now()
		WHERE id = $1 AND state = 'complete'
		RETURNING checktries`, id, at, VerifyNewBackoff.Seconds(), VerifyNewBackoffMax.Seconds()).Scan(&tries)
	if errors.Is(err, pgx.ErrNoRows) {
		return backoff(1), nil
	}
	if err != nil {
		return 0, err
	}
	return backoff(tries), nil
}
