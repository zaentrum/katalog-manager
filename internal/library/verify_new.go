package library

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/dblock"
)

// The verifier of new versions. A version the packager completed carries its
// chain (.complete over package.json, package.json over checksums.sha256,
// which lists the record and every file of the package), and nothing proves
// its bytes until something hashes them: the retire job does at the moment
// it retires an original (library.verify, the chain alone within
// library.verify.maxAge of a full verification), while a list of originals
// to retire (retireOriginals) takes a version verified before. The verifier
// verifies each complete version no one verified, one at a time, the one
// completed last first (its files, written just now, are the likeliest to be
// in the share's cache still, and its original the nearest to being retired;
// those that wait are verified once the new ones are, when packaging is
// quiet), in full (every listed file's hash), and notes it as
// the fill run notes one: verifiedat the moment it began, verifiedlevel full,
// only while the version is what it read (complete, in that folder, of the
// package its package.json names, and noted by no one meanwhile). A version
// whose chain does not hold, whose folder lies outside the library or whose
// package.json is another package's keeps that failure beside it (checks.go);
// one whose checksums are pending, of which a file was missed though something
// lies there, or whose folder or package the catalog changed while it was read,
// keeps only a wait.Each is said in the log and
// read again after VerifyNewBackoff, twice as long each time after, at most
// VerifyNewBackoffMax, a restart between or not. One whose note could not be
// written waits in the process's memory alone, and one that went or that
// another verified meanwhile waits for no one. A storage that is away ends the
// pass, with nothing kept: what waits for it is read once it is back.
// It reads the library and writes nothing in it, all of it on one
// connection, the one that holds its lock; a shutdown stops it at the files
// it is at (a verification reads verifyReads at once), and one that comes
// once every file is hashed lets the note be written. It runs with
// library.layout=v2 and library.verify.new on (the default), every
// VerifyNewInterval, in one instance at a time.

// VerifyNewInterval is how often the verifier looks for versions to verify.
const VerifyNewInterval = time.Minute

// VerifyNewBackoff is how long a version the verifier left waits the first
// time; VerifyNewBackoffMax the longest it waits.
const (
	VerifyNewBackoff    = 6 * time.Hour
	VerifyNewBackoffMax = 7 * 24 * time.Hour
)

// verifyLock is the verifier's lock, of its schema.
const verifyLock = `hashtext('library-verifier/' || current_schema())`

// Verifier verifies the catalog's new versions.
type Verifier struct {
	pool *pgxpool.Pool
	cfg  config.Config
	now  func() time.Time
	read func(ctx context.Context, dir string, full bool) (*Chain, error) // VerifyVersionContext

	mu   sync.Mutex
	left map[string]leftVersion
	said string // the problem of its setting said last
}

// leftVersion is a version the verifier left: when, and how many times.
type leftVersion struct {
	at    time.Time
	times int
}

// NewVerifier is the verifier of the catalog pool, its library where cfg
// puts it.
func NewVerifier(pool *pgxpool.Pool, cfg config.Config) *Verifier {
	return &Verifier{pool: pool, cfg: cfg, now: time.Now, read: VerifyVersionContext, left: map[string]leftVersion{}}
}

// VerifyReport is what a pass did.
type VerifyReport struct {
	Verified int   // versions verified in full and noted so
	Bytes    int64 // the bytes of their packages' files
	Left     int   // versions left unverified, to be tried again after their wait
	Changed  int   // versions that went, or that another verified, while they were read
}

// backoff is how long a version left times times waits.
func backoff(times int) time.Duration {
	d := VerifyNewBackoff
	for i := 1; i < times && d < VerifyNewBackoffMax; i++ {
		d *= 2
	}
	return min(d, VerifyNewBackoffMax)
}

// Run verifies every interval until ctx ends.
func (v *Verifier) Run(ctx context.Context) {
	t := time.NewTicker(VerifyNewInterval)
	defer t.Stop()
	for {
		if _, err := v.Pass(ctx); err != nil && ctx.Err() == nil {
			log.Print("library: the verifier: " + err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Pass verifies the versions waiting, one at a time, until none is left, the
// settings stop it (read again after each) or ctx ends (no error then), under
// the verifier's lock: another instance verifying, this one does nothing. It
// asks all it asks through the lock's connection, which is none of the pool's
// (a version may take hours to read), so a pass ends with it.
func (v *Verifier) Pass(ctx context.Context) (VerifyReport, error) {
	rep, err := v.pass(ctx)
	if ctx.Err() != nil {
		return rep, nil
	}
	return rep, err
}

func (v *Verifier) pass(ctx context.Context) (VerifyReport, error) {
	var rep VerifyReport
	v.mu.Lock()
	defer v.mu.Unlock()
	if on, err := v.on(ctx, v.pool); err != nil || !on {
		return rep, err
	}
	conn, err := dblock.Open(ctx, v.pool, dblock.Verifier, 0)
	if errors.Is(err, dblock.ErrNoPlace) {
		return rep, nil // this process verifies already
	}
	if err != nil {
		return rep, err
	}
	defer conn.Close()
	var locked bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+verifyLock+`)`).Scan(&locked); err != nil || !locked {
		return rep, err
	}
	q := conn.Q()
	for ctx.Err() == nil {
		w, err := v.next(ctx, q)
		if err != nil || w == nil {
			return rep, err
		}
		if err := v.verify(ctx, q, *w, &rep); errors.Is(err, errRest) {
			return rep, nil
		} else if err != nil {
			return rep, err
		}
		if on, err := v.on(ctx, q); err != nil || !on {
			return rep, err
		}
	}
	return rep, nil
}

// on reports whether the settings let the verifier verify, and says once a
// value of library.verify.new it cannot read (one it takes for on).
func (v *Verifier) on(ctx context.Context, q Querier) (bool, error) {
	set, err := ReadSettings(ctx, q)
	if err != nil {
		return false, err
	}
	problem := ""
	for _, p := range set.Problems {
		if strings.HasPrefix(p, SettingVerifyNew+" ") {
			problem = p
		}
	}
	if problem != v.said && problem != "" {
		log.Print("library: the verifier: " + problem)
	}
	v.said = problem
	return set.V2() && set.VerifyNew, nil
}

// waiting is a version the verifier verifies, as its row has it.
type waiting struct {
	id, itemID, dir, packageID string
}

// errRest is a pass that ends because a storage is away: the next minute asks
// for the same version again.
var errRest = errors.New("a storage is away")

// next is the complete version no one verified that was completed last, of
// those whose wait is over, and none on a storage that is away; nil when there
// is none.
func (v *Verifier) next(ctx context.Context, q Querier) (*waiting, error) {
	now := v.now()
	skip := make([]string, 0, len(v.left)) // never nil: NOT (id = ANY(NULL)) would match no row
	for id, l := range v.left {
		switch since := now.Sub(l.at); {
		case since < backoff(l.times):
			skip = append(skip, id)
		case since > backoff(l.times)+VerifyNewBackoffMax:
			// not read again since its wait was over: the catalog holds it
			// unverified no more
			delete(v.left, id)
		}
	}
	var w waiting
	err := q.QueryRow(ctx, `SELECT id, item_id, dir, packageid FROM com_nalet_katalog_itemversions
		WHERE state = 'complete' AND verifiedat IS NULL AND dir IS NOT NULL AND packageid IS NOT NULL
		  AND (retryat IS NULL OR retryat <= $2)
		  AND NOT (id = ANY($1::text[])) AND `+PathsOf(v.cfg).TitleThere(ctx, "item_id")+`
		ORDER BY completedat DESC NULLS LAST, id LIMIT 1`, skip, now).Scan(&w.id, &w.itemID, &w.dir, &w.packageID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &w, nil
}

// verify verifies the version w in full and notes it verified on q, or
// leaves it, saying why; it counts what it did in rep. An error is the
// catalog's, or errRest; ctx ending stops it at the files it is at, nothing
// noted, and once every file is hashed it notes the version all the same.
func (v *Verifier) verify(ctx context.Context, q Querier, w waiting, rep *VerifyReport) error {
	left := func(wait time.Duration, why string) {
		rep.Left++
		log.Printf("library: the verifier left version %s of %s unverified, to try again in %s: %s", w.id, w.itemID,
			DurationText(wait), why)
	}
	// what the check found is kept beside the version
	failed := func(f *Failure) {
		if wait, kept := KeepFailure(context.WithoutCancel(ctx), q, w.id, w.dir, w.packageID, v.now(), f); kept {
			left(wait, f.Sentence)
			return
		}
		// the version is no longer what was read, or nothing can be written
		v.later(w.id, left, "the catalog changed its folder or its package while it was read, or its row can't be written: "+f.Sentence)
	}
	// it says nothing of the version: only when it is read again is kept
	wait := func(why string) error {
		d, err := keepWait(context.WithoutCancel(ctx), q, w.id, v.now())
		if err != nil {
			v.later(w.id, left, why)
			return err
		}
		left(d, why)
		return nil
	}
	dir := filepath.Clean(w.dir)
	if !Within(PathsOf(v.cfg).Holding(dir).Root, dir) {
		failed(&Failure{Sentence: "its folder " + w.dir + " lies outside the library"})
		return nil
	}
	began, since := v.now(), time.Now()
	c, err := v.read(ctx, dir, true)
	if err != nil && ctx.Err() != nil {
		return nil // stopped at a file: it waits for the next pass
	}
	if err != nil {
		f, there, away := FailureOf(ctx, PathsOf(v.cfg), dir, since, err)
		switch {
		case away != "":
			// it says nothing of the version, which waits for its storage alone
			log.Printf("library: the verifier left version %s of %s, without a result: %s", w.id, w.itemID, away)
			return errRest
		case f != nil:
			failed(f)
			return nil
		case there != "":
			// it holds up no other
			return wait(there)
		}
		return wait(chainFailure + err.Error())
	}
	if c.Pending {
		return wait(ErrChecksumsPending.Error())
	}
	if f := AnotherPackage(c, &w.packageID); f != nil {
		failed(f)
		return nil
	}
	// proven: the note is written even when ctx ends now
	note := context.WithoutCancel(ctx)
	tag, err := q.Exec(note, `UPDATE com_nalet_katalog_itemversions SET verifiedat = $5, verifiedlevel = $6,
			modifiedat = now()
		WHERE id = $1 AND item_id = $2 AND state = 'complete' AND dir = $3 AND packageid = $4 AND verifiedat IS NULL
		  AND (failedat IS NULL OR failedat < $5)`,
		w.id, w.itemID, w.dir, w.packageID, began, VerifyFull)
	if err != nil {
		v.later(w.id, left, "its note could not be written: "+err.Error())
		return err
	}
	if tag.RowsAffected() == 1 {
		delete(v.left, w.id)
		rep.Verified++
		rep.Bytes += c.SizeBytes
		log.Printf("library: the verifier verified version %s of %s in full: %d files, %d bytes, in %s", w.id, w.itemID,
			len(c.Listed), c.SizeBytes, v.now().Sub(began).Round(time.Second))
		return nil
	}
	var state string
	var verified *time.Time
	var since2 bool // another check of it failed while it was read
	err = q.QueryRow(note, `SELECT state, verifiedat, COALESCE(failedat >= $2, false)
		FROM com_nalet_katalog_itemversions WHERE id = $1`, w.id, began).Scan(&state, &verified, &since2)
	switch {
	case err == nil && state == VersionComplete && verified == nil && since2:
		delete(v.left, w.id)
		rep.Changed++
		log.Printf("library: the verifier did not note version %s of %s: another check of it failed meanwhile", w.id, w.itemID)
		return nil
	case errors.Is(err, pgx.ErrNoRows) || err == nil && (state != VersionComplete || verified != nil):
		delete(v.left, w.id)
		rep.Changed++
		what := "it is " + state + " now"
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			what = "the catalog holds it no more"
		case verified != nil:
			what = "another verified it"
		}
		log.Printf("library: the verifier did not note version %s of %s: %s", w.id, w.itemID, what)
		return nil
	case err != nil:
		v.later(w.id, left, "its row could not be read again once its note was not written: "+err.Error())
		return err
	}
	return wait("the catalog changed its folder or its package while it was read")
}

// later has the version id wait in the process's memory, where the catalog
// could not be written: read again at once, it would be read every minute.
func (v *Verifier) later(id string, left func(time.Duration, string), why string) {
	l := v.left[id]
	l.at, l.times = v.now(), l.times+1
	v.left[id] = l
	left(backoff(l.times), why)
}
