package library

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/dblock"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The retire job (platform-library/1, section 4). With library.originals set
// to delete-after-package, katalog-manager deletes a title's original once a
// version made of it is complete for library.retire.delay, unless the title
// is held (items.retirehold), when every step that reads the original is
// over: none waits or runs, and a failed one has no attempt left.
//
//  1. Claim (tx A): the source is retiring; the id and the moment of its
//     event and its trash folder are noted, and the retire step runs.
//  2. Verify: the original is the file recorded (its size and quick hash),
//     the version's chain holds (every file's hash too, unless a full
//     verification within library.verify.maxAge did that), and so does the
//     source's record, which keeps the copies of its sidecars.
//  3. Record the original-deleted event in the item's folder, unless it is:
//     what the package does not carry of the original (the deletion gate)
//     is what the deletion accepts: nothing but what the master spec drops
//     by design (ADR-0015, SpecDropped). What the records leave unknown is no
//     loss to accept (SubtitlesUnknown): such an original, and one whose
//     package lacks more than the spec drops, is held before it is claimed,
//     as for its surround, until another version is complete; one whose
//     chapters or picture area the catalog lacks (Unshown) is not due.
//  4. Move the original and its sidecars into the trash, .work/trash/<day>/
//     <sourceId>/, and ask everything again once they lie there: where it may
//     not go any more they are put back (retire_move.go). An original lies in its version's folder
//     (versions/<versionId>/original.<ext>) from its first version on, its
//     sidecars where it arrived; one from before, where it arrived, with
//     them. The folder of its version stays, its version.json naming it.
//  5. tx B: the source is deleted; its playback row is an original's, which
//     points at its record; its sidecars' subtitle rows point at the
//     package's renditions made of them, or at their copies in the record,
//     their ids kept; the retire step is done, saying what was lost. Then a
//     trash grace of 0 unlinks the files in the trash, and the arrival folders
//     left empty are pruned.
//
// A mismatch before the event fails the retire step with the file's name
// and keeps the original: nothing is deleted, and the source is present
// again. A source left retiring by a crash resumes where it stopped: an
// event recorded is not written again, files in the trash are not moved
// again, but asked again where they lie, and put back where they may not go.
// Until its deletion is noted, a retirement is called off when the
// policy is keep again, the title is held, its pipeline reads the original
// again, or another version of the title is complete than the one it goes by;
// one whose event is recorded has the event taken back first (off). It is asked
// in the transaction the file is moved in, before and after it (retire_last.go), and
// last in the one that notes its deletion.
//
// The same job retires an original another file took the place of as its
// title's (superseded) once the title's master is verified
// (retire_superseded.go), deletes an extra's original once its folder is
// recorded and verified (extras get no event), removes a superseded version after
// library.superseded.grace (cleanup.go), moves a legacy package folder a
// version replaced to .work/legacy/, and deletes the trash's and the legacy
// folder's days once their grace is over. A pass runs at most once a minute,
// in one instance at a time (advisory locks), and retires at most
// library.retire.rate originals. It does nothing while library.layout is
// legacy.

// RetiredBy is who deletes an original after packaging, as its event and
// its row say.
const RetiredBy = "katalog-manager (library.originals=delete-after-package)"

// RetireReason is why, as the event says.
const RetireReason = "originals are not kept: the package is the record"

// Authority is on whose word an original is retired, as its event and its
// row say: the policy's (library.originals=delete-after-package: the retire
// job), or an admin's list (retireOriginals: RetireList). A retirement on the
// policy's word is called off once the policy keeps originals again; one on
// an admin's is not, as the admin asked for it whatever the policy, nor once
// the job finishes it. Either is called off when the title is held, its pipeline
// reads the original again, or another version of it is complete, until the
// original is moved.
type Authority struct {
	By, Reason string
	Policy     bool
	// Recheck, when it is set, says why the retirement of s no longer
	// holds on this word, "" when it does: calledOff asks it again before a
	// retirement is resumed, right before its event is recorded, once every
	// wait of its own is over, and before and after the original and its package
	// are read whole (an admin's list holds the title to every condition again).
	Recheck func(ctx context.Context, s *Source) (string, error)
}

// byPolicy is the retire job's authority.
var byPolicy = Authority{By: RetiredBy, Reason: RetireReason, Policy: true}

// retireLock names the advisory locks a pass holds, and an admin's list while
// it retires an original (retireLocks).
const retireLock = "library-retire"

// The retire job's advisory locks, which a pass and an admin's list hold
// while they retire originals: the catalog's own, scoped by its schema as
// every advisory lock of the service is (retireLockKey), and, first, the one
// a release before it holds alone, unscoped (retireLockLegacy). An instance
// of each runs beside the other while a release rolls out: holding both, no
// pass and no list of either release runs meanwhile. They are taken in this
// order and let go of in the other, everywhere.
const (
	retireLockLegacy = `hashtext('` + retireLock + `')`
	retireLockKey    = `hashtext('` + retireLock + `/' || current_schema())`
)

var retireLocks = []string{retireLockLegacy, retireLockKey}

// lockSession is a connection whose session takes the retire job's locks.
type lockSession interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// tryRetireLocks takes the retire job's locks on conn, both or neither: false
// when another holds one of them.
func tryRetireLocks(ctx context.Context, conn lockSession) (bool, error) {
	for i, key := range retireLocks {
		var locked bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(`+key+`)`).Scan(&locked); err != nil || !locked {
			unlockRetire(ctx, conn, i)
			return false, err
		}
	}
	return true, nil
}

// lockPoll is how often a pass tries the retire job's locks again while it
// waits for them (Retirer.lockWait).
const lockPoll = 50 * time.Millisecond

// waitRetireLocks takes the retire job's locks on conn as tryRetireLocks
// does, trying again for up to wait while another holds one of them: the
// unscoped one is every catalog's of a database, and a pass of another
// catalog holds it for a moment.
func waitRetireLocks(ctx context.Context, conn lockSession, wait time.Duration) (bool, error) {
	deadline := time.Now().Add(wait)
	for {
		locked, err := tryRetireLocks(ctx, conn)
		if err != nil || locked || !time.Now().Before(deadline) {
			return locked, err
		}
		if !sleepCtx(ctx, lockPoll) {
			return false, nil
		}
	}
}

// unlockRetire lets go of the first n of the retire job's locks on conn, the
// last first.
func unlockRetire(ctx context.Context, conn lockSession, n int) {
	for i := n - 1; i >= 0; i-- {
		_, _ = conn.Exec(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(`+retireLocks[i]+`)`)
	}
}

// SurroundHeld is why an original whose title's current package has no 5.1
// of the surround it had is kept (owner decision 2026-10-07): the package
// must carry it before the original goes, where the packager makes 5.1
// companions at all (SurroundExpected; one that makes stereo alone, the
// owner's choice 2026-11-02, holds none).
const SurroundHeld = "its package has no 5.1 of the source's surround; re-encode it first"

// SpecHeld is why an original is kept whose package lacks more of it than
// the master spec drops by design (ADR-0015, decision 2: SpecDropped), the
// names of the deletion gate beyond that, in words (LossWords): it is kept
// until the title is packaged again.
func SpecHeld(beyond []string) string {
	return "not in the package: " + LossesWords(beyond) + "; kept until: the title is packaged again"
}

// SpecHeldOf is SpecHeld of what the gate g names beyond the spec, but an
// original in fields (Gate.Scan) and one that carries closed captions
// (Gate.Captions), said in words of their own: no package lets them go.
func SpecHeldOf(g Gate) string {
	beyond := g.Beyond()
	var own []string
	for _, c := range []struct{ name, why string }{{"interlaced", g.Scan}, {"closedCaptions", g.Captions}} {
		if c.why != "" && slices.Contains(beyond, c.name) {
			beyond = slices.DeleteFunc(slices.Clone(beyond), func(n string) bool { return n == c.name })
			own = append(own, c.why)
		}
	}
	var says []string
	if len(beyond) > 0 {
		says = append(says, SpecHeld(beyond))
	}
	return strings.Join(append(says, own...), "; ")
}

// heldFor marks, in the details of a retire step held for what its package
// lacks (its surround, or more than the spec drops), the version whose
// package lacked it: the job looks at the original again once another
// version is complete.
const heldFor = "held for version "

// gateOf is the deletion gate of the version versionID of the item folder
// itemDir for the original s, its title's admins' corrections of its track
// languages read (TrackCorrections), and what the contract's check names
// logged (sayReasons).
func (r *Retirer) gateOf(ctx context.Context, itemDir, versionID string, s *Source) (Gate, error) {
	facts, err := FactsOf(ctx, r.pool, s)
	if err != nil {
		return Gate{}, err
	}
	g, err := ReadGateWith(itemDir, versionID, facts, s.ID)
	if err == nil {
		r.sayReasons(s, map[string]Gate{versionID: g})
	}
	return g, err
}

// heldBy ends those details: the number of the deletion check that said so.
// What an older one said is no verdict of this one: the job looks at such an
// original again.
var heldBy = fmt.Sprintf(", check %d", RecordLogic)

// HeldDetails are the details of a retire step held for what the package of
// the version versionID lacks.
func HeldDetails(versionID string) string { return heldFor + versionID + heldBy }

// HeldForSurround is the SQL condition that the title item's retire is held
// for its surround (its current package has no 5.1 of it): its retire step
// held for the version complete now, as the retire job holds one, saying so
// (one held for more than the spec drops is not).
func HeldForSurround(item string) string {
	return `EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps hr
		JOIN com_nalet_katalog_itemversions hv ON hv.item_id = hr.item_id AND hv.state = 'complete'
		WHERE hr.item_id = ` + item + ` AND hr.step = 'retire' AND hr.status = 'failed'
		  AND hr.details LIKE '` + heldFor + `' || hv.id || '%' AND hr.error = '` + strings.ReplaceAll(SurroundHeld, "'", "''") + `')`
}

// errHeld says an original is kept for what its package lacks, its
// retirement's why saying what.
var errHeld = errors.New("kept for what its package lacks")

// errCalledOff says a hold was not written: a read of the original landed
// since the gate was read, and the gate says otherwise now. The next pass
// looks at the original again.
var errCalledOff = errors.New("a read of its original landed meanwhile")

// heldWhyOf is why a hold keeps the original of the gate g, "" where the gate
// holds none.
func heldWhyOf(g Gate) string {
	switch {
	case g.Unknown != "":
		return g.Unknown + "; the original is kept"
	case len(g.Beyond()) > 0:
		return SpecHeldOf(g)
	}
	return ""
}

// reportOf is the report of the catalog's read of an original in f, nil for
// none.
func reportOf(f GateFacts) []byte {
	if f.Captions == nil {
		return nil
	}
	return f.Captions.Report
}

// beforeHeld is a test's seam: called right before a hold reads the gate
// again; nil in the service.
var beforeHeld func()

// Retirer runs the retire job.
type Retirer struct {
	pool  *pgxpool.Pool
	cfg   config.Config
	steps *processing.Steps
	now   func() time.Time
	every time.Duration
	last  time.Time
	// lockWait is how long a pass waits for the retire job's locks while
	// another holds one of them before it does nothing.
	lockWait time.Duration
	// fileWait is how long the deletion of a file waits for who writes the
	// catalog's files (Look's own when 0).
	fileWait time.Duration
	// legacyAt and legacyID are how far the sweep of the legacy package
	// folders got in this process: the versions completed up to then.
	legacyAt time.Time
	legacyID string
	// legacyAgain are those whose folder stayed as it was looked at last.
	legacyAgain []packaged
	// said is what say logged last of each subject, under its lock saying:
	// two runs of a list may ask the check of a title at once, and work a disk
	// did not answer goes on beside the next (within).
	saying sync.Mutex
	said   map[string]string
	// kept are the originals a pass names as kept (Report.Kept), under saying,
	// and lastKept what the last pass that did nothing else said of them.
	kept     []Kept
	lastKept string
	// limits are how long a disk may take (retire_wait.go), and resting, under
	// saying, until when an original whose disk did not answer is left alone.
	limits  limits
	resting map[string]time.Time
	// stay are the superseded versions kept, or that could not be removed, when they were
	// looked at last, by the turn that was, under saying; turns counts those (inTurn).
	stay  map[string]int
	turns int
	// running is the pass Sweep started that has not ended yet, nil for none.
	running chan passed
	// extraGate is the deletion gate of an extra's original (ExtraGate; a
	// test's own when set).
	extraGate func(dir string) (Gate, error)
}

// NewRetirer is the retire job of the catalog's pool, at the paths cfg
// configures, reporting the retire step through steps.
func NewRetirer(pool *pgxpool.Pool, cfg config.Config, steps *processing.Steps) *Retirer {
	return &Retirer{pool: pool, cfg: cfg, steps: steps, now: time.Now, every: time.Minute, lockWait: 10 * time.Second,
		said: map[string]string{}, limits: theLimits, resting: map[string]time.Time{}}
}

// passed is what a pass did.
type passed struct {
	rep Report
	err error
}

// Report is what a pass did.
type Report struct {
	Originals int // originals deleted
	Extras    int // extras' originals deleted
	Versions  int // superseded versions removed
	Legacy    int // legacy package folders moved aside
	Purged    int // days of the trash and of the legacy folder deleted
	Held      int // originals kept: their package lacks their surround, or more than the spec drops
	Failed    int // originals, extras and versions that could not be
	// Superseded is how many superseded originals were deleted
	// (retire_superseded.go), and ForAnAdmin how many were held for an
	// admin's decision.
	Superseded int
	ForAnAdmin int
	// Kept are the originals the pass named as kept, each saying why: one
	// not due as what its package can't show isn't known (KeptUnshown), a
	// superseded one with no record to tell what it carries (KeptNoRecord),
	// one held for a track whose label differs from its stream's, with both
	// (KeptLabel).
	Kept []Kept
}

// Kept is an original a pass named as kept: its source, its title, why, and
// for what (KeptUnshown, KeptNoRecord).
type Kept struct{ SourceID, ItemID, Why, For string }

// What an original a pass names is kept for.
const (
	KeptUnshown  = "unshown"   // its chapters or its picture area are not known (Unshown)
	KeptNoRecord = "no record" // a superseded original no record of which tells what it carries
	KeptLabel    = "label"     // a package track's label is no label of its stream's language, both said
	KeptCaptions = "captions"  // its closed captions aren't known yet
	KeptExtra    = "extra"     // an extra's original the deletion gate keeps, Why saying why (ExtraGate)
	// KeptSuperseded is a superseded original kept against its master (a
	// hold, or what its records can't tell), the hold saying why
	KeptSuperseded = "superseded"
)

// keptOf is how many of kept are kept for what.
func keptOf(kept []Kept, what string) int {
	n := 0
	for _, k := range kept {
		if k.For == what {
			n++
		}
	}
	return n
}

// String says what the pass did; "" when it did nothing.
func (r Report) String() string {
	var out []string
	for _, c := range []struct {
		n    int
		what string
	}{{r.Originals, "originals deleted"}, {r.Extras, "extras' originals deleted"}, {r.Versions, "superseded versions removed"},
		{r.Legacy, "legacy package folders moved aside"}, {r.Purged, "days of the trash and the legacy folder deleted"},
		{r.Superseded, "superseded originals deleted"}, {r.Held, "originals kept for what their package lacks"},
		{r.ForAnAdmin, "superseded originals kept for an admin"}, {r.Failed, "failed"},
		{keptOf(r.Kept, KeptUnshown), "originals kept until their chapters and picture area are known"},
		{keptOf(r.Kept, KeptNoRecord), "superseded originals kept for want of a record"},
		{keptOf(r.Kept, KeptLabel), "originals kept for a track labelled otherwise than its original's"},
		{keptOf(r.Kept, KeptCaptions), "originals kept until their closed captions are read"}} {
		if c.n > 0 {
			out = append(out, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	// the extras' originals the gate keeps, by why
	extras := map[string]int{}
	var whys []string
	for _, k := range r.Kept {
		if k.For == KeptExtra {
			if extras[k.Why] == 0 {
				whys = append(whys, k.Why)
			}
			extras[k.Why]++
		}
	}
	sort.Strings(whys)
	for _, why := range whys {
		out = append(out, fmt.Sprintf("%d extras' originals kept: %s", extras[why], why))
	}
	return strings.Join(out, ", ")
}

// Sweep runs a pass when the last one began a minute ago or longer and is over:
// the retry sweep calls it on each of its rounds. It waits a moment for the pass
// (limits.sweep) and leaves one that takes longer to go on by itself, so that the
// sweep's other work waits for no disk. It says what the pass that ended did.
func (r *Retirer) Sweep(ctx context.Context) (string, error) {
	var wait time.Duration
	if r.running == nil {
		now := r.now()
		if !r.last.IsZero() && now.Sub(r.last) < r.every {
			return "", nil
		}
		r.last, wait = now, r.limits.sweep
		running := make(chan passed, 1)
		r.running = running
		go func() {
			rep, err := r.Pass(ctx)
			running <- passed{rep, err}
		}()
	}
	var did passed
	select {
	case did = <-r.running:
		r.running = nil
	case <-time.After(wait):
		return "", nil
	}
	rep, err := did.rep, did.err
	said := rep.String()
	// what it keeps, and nothing else, it says once until that changes
	if kept := (Report{Kept: rep.Kept}); said == kept.String() && said != "" {
		if said == r.lastKept {
			return "", err
		}
		r.lastKept = said
	}
	return said, err
}

// Pass runs the job once, with library.layout=v2, in one instance at a time,
// holding the retire job's locks (retireLocks): another instance's pass (or
// an admin's list) running, it waits for them a moment (lockWait), then does
// nothing.
func (r *Retirer) Pass(ctx context.Context) (Report, error) {
	var rep Report
	set, err := ReadSettings(ctx, r.pool)
	if err != nil {
		return rep, fmt.Errorf("the library's settings: %w", err)
	}
	if !set.V2() {
		return rep, nil
	}
	// a setting the job can't read is said once, until it changes
	problem := ""
	for _, p := range set.Problems {
		if strings.HasPrefix(p, SettingSupersededAccept+" ") {
			problem = "the retire job: " + p
		}
	}
	r.say("setting:"+SettingSupersededAccept, problem)
	r.named()
	defer r.named()
	// The locks are held on a connection of their own: the pass asks the pool.
	conn, err := dblock.Open(ctx, r.pool, dblock.Retire, r.lockWait)
	if errors.Is(err, dblock.ErrNoPlace) {
		return rep, nil
	}
	if err != nil {
		return rep, err
	}
	defer conn.Close()
	if locked, err := waitRetireLocks(ctx, conn, r.lockWait); err != nil || !locked {
		return rep, err
	}
	defer unlockRetire(ctx, conn, len(retireLocks))
	// Each step asks, between two originals or folders, whether the locks are
	// held still, and stops where they are not.
	ctx = dblock.Under(ctx, conn)
	p := PathsOf(r.cfg)
	now := r.now().UTC()
	var errs []error
	away := r.away(ctx)
	r.say("away", away)
	if away == "" {
		errs = append(errs, r.retireAll(ctx, p, set, now, &rep))
	}
	n, failed, err := r.removeVersions(ctx, p, set, now, set.RetireRate)
	rep.Versions, rep.Failed = n, rep.Failed+failed
	errs = append(errs, err)
	if away == "" {
		rep.Legacy, err = r.cleaned(ctx, "the legacy package folders", func(ctx context.Context) (int, error) {
			return r.legacyPackages(ctx, p, set, now)
		})
		errs = append(errs, err)
	}
	rep.Purged, err = r.cleaned(ctx, "the trash", func(ctx context.Context) (int, error) { return r.purgeAll(ctx, p, set, now) })
	errs = append(errs, err)
	rep.Kept = r.named()
	errs = append(errs, dblock.Lost(ctx))
	return rep, errors.Join(errs...)
}

// retireAll is the part of a pass that retires originals, all of the first
// storage: what lies in the trash and is not retired goes back, then the
// originals, the superseded ones and the extras' go. rep says what it did.
func (r *Retirer) retireAll(ctx context.Context, p Paths, set Settings, now time.Time, rep *Report) error {
	var errs []error
	_, err := r.cleaned(ctx, "the originals in the trash", func(ctx context.Context) (int, error) { return r.strays(ctx, p) })
	errs = append(errs, err)
	_, err = r.cleaned(ctx, "the held originals", func(ctx context.Context) (int, error) { return r.refilled(ctx, p) })
	errs = append(errs, err)
	n, held, failed, err := r.originals(ctx, p, set, now, set.RetireRate)
	rep.Originals, rep.Held, rep.Failed = n, held, failed
	errs = append(errs, err)
	// A superseded original goes on the replace's word, whatever
	// library.originals says.
	if left := set.RetireRate - n - held - failed; left > 0 {
		n, held, failed, err = r.supersededOriginals(ctx, p, set, now, left)
		rep.Superseded, rep.ForAnAdmin, rep.Failed = n, held, rep.Failed+failed
		errs = append(errs, err)
	}
	if used := rep.Originals + rep.Superseded + rep.Held + rep.ForAnAdmin + rep.Failed; set.DeleteOriginals() && used < set.RetireRate {
		n, failed, err = r.extras(ctx, p, set, now, set.RetireRate-used)
		rep.Extras, rep.Failed = n, rep.Failed+failed
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// cleaned has clean, which cleans up what of names, ask the disk within its time.
// One that takes longer goes on by itself, said once.
func (r *Retirer) cleaned(ctx context.Context, what string, clean func(context.Context) (int, error)) (int, error) {
	n, err := within(ctx, r, what, r.patience(), clean)
	msg := ""
	if later := new(unanswered); errors.As(err, &later) {
		msg, err = "the clean-up of "+what+" goes on: "+later.msg, nil
	}
	r.say(what, msg)
	return n, err
}

// say logs msg of the subject key once, until it says something else.
func (r *Retirer) say(key, msg string) {
	r.saying.Lock()
	defer r.saying.Unlock()
	if r.said[key] == msg {
		return
	}
	if msg == "" {
		delete(r.said, key)
		return
	}
	r.said[key] = msg
	log.Printf("library: %s", msg)
}

// sayReasons logs what the contract's deletion check names of the original s
// against its versions, in the check's own words, once until its answer
// changes: the console says the same in words of its own (LossWords).
func (r *Retirer) sayReasons(s *Source, against map[string]Gate) {
	var says []string
	for _, vid := range slices.Sorted(maps.Keys(against)) {
		if why := against[vid].Reasons(); why != "" {
			says = append(says, "against version "+vid+": "+why)
		}
	}
	msg := ""
	if len(says) > 0 {
		msg = fmt.Sprintf("the deletion check of original %s of item %s names, %s", s.ID, s.ItemID, strings.Join(says, "; "))
	}
	r.say("check:"+s.ID, msg)
}

// originals resumes the retirements left retiring, then, with the policy
// on, retires the originals that are due, at most budget in all: it
// answers how many were deleted, how many were kept for their surround and
// how many failed.
func (r *Retirer) originals(ctx context.Context, p Paths, set Settings, now time.Time, budget int) (done, held, failed int, err error) {
	todo, err := querySources(ctx, r.pool, `SELECT `+sourceCols+` FROM com_nalet_katalog_itemsources
		WHERE state = 'retiring' AND NOT (id = ANY($2))
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_items i
			WHERE i.id = com_nalet_katalog_itemsources.item_id AND NOT (`+onFirst+`))
		ORDER BY retireeventat, id LIMIT $1`, budget, r.waits())
	if err != nil {
		return 0, 0, 0, fmt.Errorf("the originals being retired: %w", err)
	}
	if set.DeleteOriginals() {
		waiting, err := r.waiting(ctx, set, now)
		if err != nil {
			return 0, 0, 0, fmt.Errorf("the originals that wait for what their package can't show: %w", err)
		}
		r.keep(waiting...)
		if err := unshownNotWaiting(ctx, r.pool); err != nil {
			return 0, 0, 0, fmt.Errorf("the originals that wait on their captions alone: %w", err)
		}
	}
	if set.DeleteOriginals() && len(todo) < budget {
		ids, err := r.dueSources(ctx, set, now, budget-len(todo))
		if err != nil {
			return 0, 0, 0, fmt.Errorf("the originals due: %w", err)
		}
		for _, id := range ids {
			s, err := SourceByID(ctx, r.pool, id)
			if err != nil {
				return 0, 0, 0, err
			}
			if s != nil {
				todo = append(todo, s)
			}
		}
	}
	var errs []error
	for _, s := range todo {
		if ctx.Err() != nil || dblock.Lost(ctx) != nil {
			break
		}
		deleted, err := r.retire(ctx, p, set, now, s)
		switch {
		case errors.Is(err, errHeld):
			held++
		case err != nil:
			failed++
			errs = append(errs, err)
		case deleted:
			done++
		}
	}
	return done, held, failed, errors.Join(errs...)
}

// originalStepsOver holds when no step of the item $item that reads its
// original waits or runs, and none failed with an attempt left; $steps are
// those steps.
func originalStepsOver(item, steps string) string {
	return `NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p
		WHERE p.item_id = ` + item + ` AND p.step = ANY(` + steps + `::text[])
		  AND (p.status IN ('pending', 'in_progress') OR (p.status = 'failed' AND p.nextretryat IS NOT NULL)))`
}

// dueSources are the present originals whose retirement is due, the ones of
// the versions completed first first: of a complete version for the delay,
// the title not held, its steps that read the original over, and its retire
// step not failed (unless its retry is due, or it was kept for what its
// package lacked in another version than the one complete now, or by an older
// deletion check), and what its
// package can't show known (Unshown): its chapters in the catalog, its
// picture area measured. A catalog that can't tell the last has none due.
func (r *Retirer) dueSources(ctx context.Context, set Settings, now time.Time, n int) ([]string, error) {
	if ready, err := unshownReady(ctx, r.pool); err != nil {
		return nil, err
	} else if !ready {
		r.say("unshown", "no original is retired: the catalog can't tell their chapters and picture areas (migrations 054 "+
			"and 055 are not applied)")
		return nil, nil
	}
	r.say("unshown", "")
	rows, err := r.pool.Query(ctx, `SELECT s.id FROM com_nalet_katalog_itemsources s `+dueFrom+`
		  AND `+chaptersSettled("s.item_id", "s.id")+`
		  AND `+pictureAreaSettled("s.item_id", "s.id")+`
		  AND NOT (s.id = ANY($5))
		ORDER BY v.completedat, s.id
		LIMIT $4`, set.RetireDelay.Seconds(), now, processing.OriginalSteps, n, r.waits())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// dueFrom is what makes a present original due but what its package can't
// show (dueSources): $1 the delay in seconds, $2 now, $3 the steps that read
// an original.
var dueFrom = `JOIN com_nalet_katalog_items i ON i.id = s.item_id
		JOIN com_nalet_katalog_itemversions v ON v.item_id = s.item_id AND v.state = 'complete' AND s.id = ANY(v.sourceids)
		WHERE s.state = 'present' AND NOT i.retirehold AND ` + onFirst + `
		  AND v.completedat + make_interval(secs => $1::float8) <= $2::timestamptz
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p
			WHERE p.item_id = s.item_id AND p.step = ANY($3::text[])
			  AND (p.status IN ('pending', 'in_progress') OR (p.status = 'failed' AND p.nextretryat IS NOT NULL)))
		  AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps r
			WHERE r.item_id = s.item_id AND r.step = 'retire' AND r.status = 'failed'
			  AND (r.nextretryat IS NULL OR r.nextretryat > $2::timestamptz)
			  AND NOT (COALESCE(r.details, '') LIKE '` + heldFor + `%' AND r.details <> '` + heldFor + `' || v.id || '` + heldBy + `'))`

// maxWaiting is the most originals a pass names as waiting for what their
// package can't show.
const maxWaiting = 100

// waiting are the originals that would be due but that what their package
// can't show isn't known (Unshown), the first maxWaiting of them in the
// order they would be retired, each saying why, as a pass names them kept:
// none on a catalog that can't tell (dueSources says so).
func (r *Retirer) waiting(ctx context.Context, set Settings, now time.Time) ([]Kept, error) {
	if ready, err := unshownReady(ctx, r.pool); err != nil || !ready {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, `SELECT s.id, s.item_id, NOT `+chaptersSettled("s.item_id", "s.id")+`
		FROM com_nalet_katalog_itemsources s `+dueFrom+`
		  AND NOT (`+chaptersSettled("s.item_id", "s.id")+` AND `+pictureAreaSettled("s.item_id", "s.id")+`)
		ORDER BY v.completedat, s.id
		LIMIT $4`, set.RetireDelay.Seconds(), now, processing.OriginalSteps, maxWaiting)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Kept
	for rows.Next() {
		var k Kept
		var chapters bool
		if err := rows.Scan(&k.SourceID, &k.ItemID, &chapters); err != nil {
			return nil, err
		}
		k.Why, k.For = unshownPicture, KeptUnshown
		if chapters {
			k.Why = unshownChapters
		}
		r.say("source:"+k.SourceID, fmt.Sprintf("original %s of item %s is kept: %s", k.SourceID, k.ItemID, k.Why))
		out = append(out, k)
	}
	return out, rows.Err()
}

// retirement is what retiring an original takes: the source, on whose word
// (auth), its item's folder, the version that holds it, and its sidecars; by
// is who its recorded event says retires it, and why says why it was not
// retired when that is no failure (called off, or not claimed after all).
type retirement struct {
	src      *Source
	auth     Authority
	itemDir  string
	ver      *Version
	record   Doc       // the source's record, source.json
	sidecars []sidecar // its subtitle rows and the files the record lists beside it
	accepted []string
	by, why  string
	// superseded is the source that took the place of a superseded
	// original, whose retirement this is (retire_superseded.go): ver is its
	// title's master, its sidecars stay, and its title's retire step is
	// left alone; called off or failed before its event, it is superseded
	// again. lost is what deleting it gives up against the master (the
	// gate), which its row keeps, and word on whose word it goes.
	superseded string
	lost       []string
	word       string
	// read is the catalog's read of the original the gate let it go on,
	// which its event carries (captionsRead)
	read *CaptionsRead
	// checked says that the check which reads again what failed before is
	// done: a failed check of what stands for the original calls it off from
	// here on, one kept while it was read too. Never before: that check is
	// what clears a failure.
	checked bool
	// noRecord says a superseded original is held for want of a record, and
	// unknown one whose records can't tell what its master carries of it.
	noRecord, unknown bool
	// look is what it saw of the catalog's files (lookFor)
	look *Look
	// seen is its original as mayGo read it, whole: nil where it wasn't asked,
	// and then it doesn't go (deleteFiles). stands is the version whose package
	// stands for it, and stood that version's folder as it was before it was
	// read.
	seen   os.FileInfo
	stands *Version
	stood  standing
	// at is where its original lies (retire_move.go): at its place, or in the
	// trash; "" where it is nowhere, or nobody looked. went is where the files
	// beside it went, by their paths, and pruned the folders to be pruned once its
	// deletion is noted, each with its root.
	at           string
	went, pruned map[string]string
	// clock is how long its disk may take still (nil: no limit), and began when
	// this turn of it did
	clock *patience
	began time.Time
	// mark is what the title's packages were before they were asked
	// (packagesMark), which a hold notes; "" where that can't be told
	mark string
	// numbers says that the hold of it is for missing numbers alone
	// (heldForNumbers), so that a change of a package asks it again
	numbers bool
	// codes are why the gate keeps the original (Gate.keepsFor), which its hold
	// or its failure notes with it; nil where it isn't the gate that does
	codes []string
	// report is the catalog's read of the original as the gate of a hold was
	// asked with it, nil for none
	report []byte
}

// back is the state the source of rt is in again when its retirement is
// called off, or fails, before its event: present, or superseded.
func (rt *retirement) back() string {
	if rt.superseded != "" {
		return SourceSuperseded
	}
	return SourcePresent
}

// sidecar is a file beside an original that goes with it: a subtitle file
// the scanner paired (its row, and what the row points at once the original
// is gone), or one the source's record lists as copied.
type sidecar struct {
	path   string // beside the original
	asset  string // the subtitle row's id; "" for a file only the record lists
	to     string // what the row points at after
	webvtt bool   // a rendition of the package, which is WebVTT
	// kept says the file stays where it is, as a row of another item (a
	// subtitle, a playback asset) or another source names it: the row of
	// this item points at its copy all the same.
	kept bool
}

// retire takes the source s through what is left of its retirement on the
// policy's word. It answers whether the original is deleted now; an error
// when it is not and should be: the step and the row say why.
func (r *Retirer) retire(ctx context.Context, p Paths, set Settings, now time.Time, s *Source) (bool, error) {
	return r.retireOf(ctx, p, set, now, &retirement{src: s, auth: byPolicy})
}

// retireOf takes the retirement rt through what is left of it, on its
// authority's word: the one path the retire job and an admin's list both
// retire an original by. It answers whether the original is deleted now (and
// rt.why why not, when that is no failure); an error when it is not and
// should be: the step and the row say why. One whose disk does not answer in
// time (within) is left as it stands, and asked again later.
func (r *Retirer) retireOf(ctx context.Context, p Paths, set Settings, now time.Time, rt *retirement) (bool, error) {
	// A superseded original's retirement, resumed, is told by the source
	// that took its place.
	if rt.superseded == "" && rt.src.State == SourceRetiring {
		by, err := SupersededBy(ctx, r.pool, rt.src.ID)
		if err != nil {
			return false, err
		}
		rt.superseded = by
	}
	type ended struct {
		rt      retirement
		deleted bool
	}
	rt.began = time.Now()
	if why, err := r.elsewhere(ctx, rt.src.ItemID, rt.src.ArrivalPath); err != nil {
		return false, err
	} else if why != "" {
		rt.why = why
		return false, nil
	}
	if why := r.away(ctx); why != "" {
		return false, r.wait(ctx, rt, why)
	}
	its := *rt // what is left at a disk writes nothing its caller reads
	its.clock = r.patience()
	out, err := within(ctx, r, rt.src.ID, its.clock, func(ctx context.Context) (*ended, error) {
		deleted, err := r.retireNow(ctx, p, set, now, &its)
		return &ended{its, deleted}, err
	})
	if later := new(unanswered); errors.As(err, &later) {
		return false, r.wait(ctx, rt, later.msg)
	}
	if out == nil {
		return false, err // ctx ended first
	}
	*rt = out.rt
	return out.deleted, err
}

// retireNow is retireOf, for as long as the disk takes.
func (r *Retirer) retireNow(ctx context.Context, p Paths, set Settings, now time.Time, rt *retirement) (bool, error) {
	s := rt.src
	if rt.superseded != "" {
		return r.retireSuperseded(ctx, p, set, now, rt)
	}
	pl, err := PlaceOf(ctx, r.pool, s.ItemID)
	if errors.Is(err, ErrNoItem) {
		rt.why = "the title was deleted meanwhile"
		return false, nil // deleted with its item meanwhile
	}
	if err != nil {
		return false, r.fail(ctx, rt, fmt.Sprintf("the title has no folder in the library: %v; nothing is deleted", err))
	}
	rt.itemDir = p.ItemDir(pl)
	recorded, _, err := r.eventOf(rt)
	if err != nil {
		return false, r.failed(ctx, rt, err)
	}
	if err := r.resumed(ctx, rt, recorded); err != nil {
		return false, r.failed(ctx, rt, err)
	}
	if recorded != "" {
		if err := r.fromEvent(ctx, rt, recorded); err != nil {
			return false, r.notGone(ctx, rt, err)
		}
		master, err := Current(ctx, r.pool, s.ItemID)
		if err != nil {
			return false, err
		}
		if err := r.readFailed(ctx, set, now, rt, master); err != nil {
			return false, r.notGone(ctx, rt, err)
		}
	} else {
		if s.State == SourceRetiring {
			if why, err := r.calledOff(ctx, rt); err != nil {
				return false, err
			} else if why != "" {
				return false, r.callOff(ctx, rt, why)
			}
		}
		if err := r.prepare(ctx, p, set, now, rt); err != nil || rt.src == nil {
			return false, err // errHeld: kept for its surround
		}
	}
	return r.goes(ctx, p, set, now, rt)
}

// readFailed reads again, whole, what stands for the original of a retirement
// gone on with from its event, where the last check of it failed: master, the
// version whose package stands for it (nil: none, which what follows asks).
// Found whole, the failure is cleared and the retirement goes on. Not, the
// original is kept, with that sentence; where the storage is away, it waits.
func (r *Retirer) readFailed(ctx context.Context, set Settings, now time.Time, rt *retirement, master *Version) error {
	if master != nil && master.FailedAt != nil {
		began := time.Now()
		if _, err := r.verify(ctx, set, now, master, rt.clock); err != nil {
			if _, there, away := FailureOf(ctx, PathsOf(r.cfg), deref(master.Dir), began, err); there+away != "" {
				return &unanswered{msg: there + away}
			}
			return &kept{fmt.Sprintf("the original stays: version %s does not verify: %v", master.ID, err)}
		}
	}
	// where its file is: one nowhere is deleteFiles' to tell
	if rt.at != "" {
		if err := r.readOriginal(ctx, rt, rt.at); err != nil {
			return err
		}
	}
	rt.checked = true
	return nil
}

// readOriginal reads whole, at at, the original of rt where its last check
// failed (checkRetiring).
func (r *Retirer) readOriginal(ctx context.Context, rt *retirement, at string) error {
	if rt.src.FailedAt == nil {
		return nil
	}
	rt.clock.reads(rt.src.SizeBytes)
	defer rt.clock.reads(0)
	return checkRetiring(ctx, r.pool, r.cfg, rt.itemDir, rt.src, at, r.now)
}

// originalKept is what a retirement does with err of readOriginal before its
// event is recorded: a step that failed, or a wait.
func (r *Retirer) originalKept(ctx context.Context, rt *retirement, err error) error {
	var stays *kept
	if errors.As(err, &stays) {
		return r.fail(ctx, rt, stays.msg)
	}
	return r.failed(ctx, rt, err)
}

// resumed looks where the original of a retirement gone on with lies. One in the
// trash whose event is not recorded any more, or never was, is put back: it is
// looked at from the start. What went with it is put back too.
func (r *Retirer) resumed(ctx context.Context, rt *retirement, recorded string) error {
	if rt.src.State != SourceRetiring {
		return nil
	}
	if err := r.locate(rt); err != nil || recorded != "" || !rt.movedAway() {
		return err
	}
	return r.putBack(ctx, rt)
}

// goes is what is left of the retirement rt once its event is recorded: asked
// whether it may go still, its files leave their places, its deletion is noted, and
// what a trash grace of 0 or an emptied folder leaves is cleaned up. It answers
// whether it is deleted; one called off is not, and is no failure.
func (r *Retirer) goes(ctx context.Context, p Paths, set Settings, now time.Time, rt *retirement) (bool, error) {
	if err := r.mayGo(ctx, set, rt); err != nil {
		return false, r.notGone(ctx, rt, err)
	}
	if err := r.claimedStill(ctx, rt); err != nil {
		return false, r.backWith(ctx, rt, err)
	}
	if err := r.deleteFiles(ctx, p, rt); err != nil {
		return false, r.notGone(ctx, rt, err)
	}
	moveStep(stepSettled, deref(rt.src.ArrivalPath))
	if err := r.deleted(ctx, now, rt); err != nil {
		return false, r.notGone(ctx, rt, err)
	}
	r.finish(ctx, p, set, rt)
	r.say("source:"+rt.src.ID, "")
	r.say("check:"+rt.src.ID, "")
	r.say("aside:"+rt.src.ID, "")
	return true, nil
}

// claimedStill checks, right before a retirement records its event and
// before it moves its files, that its source is retiring still by the claim
// rt holds (its event's id): one called off meanwhile, or claimed again, is
// no longer this retirement's to go on with, and nothing of it is recorded or
// moved. Its row and its step are left as whoever changed it left them.
func (r *Retirer) claimedStill(ctx context.Context, rt *retirement) error {
	s := rt.src
	var state string
	var event *string
	err := r.pool.QueryRow(ctx, `SELECT state, retireeventid FROM com_nalet_katalog_itemsources WHERE id = $1`, s.ID).
		Scan(&state, &event)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		state = "gone"
	case err != nil:
		return err
	case state == SourceRetiring && event != nil && s.RetireEventID != nil && *event == *s.RetireEventID:
		return nil
	}
	return r.notOurs(rt, state)
}

// notOurs says that the source of rt, which is state now, is no longer retiring
// by the claim rt holds.
func (r *Retirer) notOurs(rt *retirement, state string) error {
	s := rt.src
	rt.why = fmt.Sprintf("its source is %s now, no longer retiring by the claim this retirement holds (event %s): "+
		"its retirement is not this one's to go on with; nothing is recorded or moved", state, deref(s.RetireEventID))
	r.say("source:"+s.ID, fmt.Sprintf("original %s of item %s is not deleted: %s", s.ID, s.ItemID, rt.why))
	return &retireFailed{msg: fmt.Sprintf("original %s of item %s: %s", s.ID, s.ItemID, rt.why)}
}

// eventOf finds the event of a retiring source, in the folder its id and
// moment name: recorded (its checksums written), or begun and not recorded;
// both "" when there is none. An unanswered while the library's disk is away,
// which an event is not there on either.
func (r *Retirer) eventOf(rt *retirement) (recorded, begun string, err error) {
	s := rt.src
	if s.State != SourceRetiring || s.RetireEventID == nil || s.RetireEventAt == nil || rt.itemDir == "" {
		return "", "", nil
	}
	dir := EventDir(rt.itemDir, *s.RetireEventAt, *s.RetireEventID, EventOriginalDeleted)
	if _, err := storage.Stat(dir); NotThere(err) {
		// the folder of events is empty once the one event of it was taken back
		return "", "", surelyNot(PathsOf(r.cfg).Root, dir, filepath.Dir(dir))
	} else if err != nil {
		return "", "", notReady(dir, err)
	}
	sums := filepath.Join(dir, SumsFile)
	if _, err := storage.Stat(sums); err == nil {
		return dir, "", nil
	} else if !NotThere(err) {
		return "", "", notReady(sums, err)
	}
	return "", dir, nil
}

// fromEvent reads what a recorded event says: the version, and what the
// deletion accepted.
func (r *Retirer) fromEvent(ctx context.Context, rt *retirement, dir string) error {
	ev, err := readEvent(dir)
	if err != nil {
		return err
	}
	vid, _ := ev.Get("versionId")
	id, _ := vid.(string)
	if rt.ver, err = VersionByID(ctx, r.pool, id); err != nil {
		return err
	}
	if rt.ver == nil {
		return &kept{fmt.Sprintf("the event %s names version %s, which the catalog does not hold", dir, id)}
	}
	acc, _ := ev.Get("accepted")
	rt.accepted = stringsOf(acc)
	by, _ := ev.Get("by")
	rt.by, _ = by.(string)
	rt.record, err = readSourceRecord(SourceDir(rt.itemDir, rt.src.ID))
	if err != nil {
		return &kept{fmt.Sprintf("the source's record cannot be read: %v", err)}
	}
	rt.sidecars, err = r.sidecarsOf(ctx, rt, false)
	if refused := new(sidecarRefused); errors.As(err, &refused) {
		return &kept{refused.msg}
	}
	return err
}

// readEvent reads the recorded event in dir: an unanswered where its disk does not
// give it, a kept where it is none, as nothing says what its deletion accepted.
func readEvent(dir string) (Doc, error) {
	path := filepath.Join(dir, EventFile)
	b, err := storage.ReadFile(path)
	if err != nil {
		return nil, notReady(path, err)
	}
	ev, err := DecodeDoc(b)
	if err != nil {
		return nil, &kept{fmt.Sprintf("its event cannot be read: %s: %v", path, err)}
	}
	return ev, nil
}

// calledOff says why the retirement rt is called off (calledOffNow), or what its
// word holds it to does not hold any more (its authority's Recheck); "" when it
// goes on.
func (r *Retirer) calledOff(ctx context.Context, rt *retirement) (string, error) {
	why, err := r.calledOffNow(ctx, r.pool, rt)
	if err != nil || why != "" || rt.auth.Recheck == nil {
		return why, err
	}
	return rt.auth.Recheck(ctx, rt.src)
}

// callOff calls a retirement off whose event is not recorded, or taken back
// (notGone): the source is present again, and the retire step waits; a
// superseded original's is superseded again, its title's retire step left alone.
func (r *Retirer) callOff(ctx context.Context, rt *retirement, why string) error {
	s := rt.src
	rt.why = why
	_, begun, err := r.eventOf(rt)
	if err != nil {
		return r.failed(ctx, rt, err) // whether an event is recorded can't be told
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, s.ItemID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET state = $2, retireeventid = NULL,
			retireeventat = NULL, trashpath = NULL, error = NULL, modifiedat = now()
		WHERE id = $1 AND state = 'retiring'`, s.ID, rt.back()); err != nil {
		return err
	}
	if rt.superseded == "" {
		if err := r.steps.UpsertIn(ctx, tx, s.ItemID, processing.StepRetire, processing.StatusPending, nil, &why); err != nil {
			return err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if begun != "" {
		_ = storage.RemoveAll(begun)
	}
	r.say("source:"+s.ID, fmt.Sprintf("the retirement of original %s of item %s is called off: %s", s.ID, s.ItemID, why))
	return nil
}

// prepare claims a present source (tx A), checks it, verifies its version
// and records its event. On a mismatch it fails the retire step and keeps
// the original; rt.src is nil when the source was not claimed after all, or
// its retirement was called off.
func (r *Retirer) prepare(ctx context.Context, p Paths, set Settings, now time.Time, rt *retirement) error {
	ver, err := r.versionOf(ctx, rt.src)
	if err != nil {
		return err
	}
	if ver == nil {
		return r.fail(ctx, rt, "no complete version holds the original any more; nothing is deleted")
	}
	rt.ver = ver
	rt.mark, _ = packagesMark(rt.itemDir)
	lacks, err := surroundLost(rt.itemDir, ver.ID, rt.src.ID)
	if err != nil {
		return r.fail(ctx, rt, fmt.Sprintf("the essences of the source and of version %s cannot be read: %v; nothing is deleted",
			ver.ID, err))
	}
	// a packager that makes stereo alone makes no 5.1 the package lacks
	if lacks {
		if lacks, err = SurroundExpected(ctx, r.pool); err != nil {
			return err
		}
	}
	if lacks {
		rt.codes = []string{keptSurround}
		if err := r.hold(ctx, rt, SurroundHeld); err != nil {
			return err
		}
		rt.src = nil
		return errHeld
	}
	// what its records leave unknown keeps it, and so does what its package
	// lacks beyond what the spec drops, before anything is claimed or
	// verified: held for the version, as for its surround, looked at again
	// once another version is complete (no retry of its own: what the
	// version's records say doesn't change); the gate is read again right
	// before the event
	facts, err := FactsOf(ctx, r.pool, rt.src)
	if err != nil {
		return err
	}
	rt.report = reportOf(facts)
	if g, err := ReadGateWith(rt.itemDir, ver.ID, facts, rt.src.ID); err == nil {
		r.sayReasons(rt.src, map[string]Gate{ver.ID: g})
		why := heldWhyOf(g)
		rt.numbers, rt.codes = heldForNumbers(g), g.keepsFor()
		if why == "" {
			letGo(ctx, r.pool, "com_nalet_katalog_itemsources", rt.src.ID)
		}
		// whether its retirement waits on its captions alone, that the
		// captions backfill reads them first: nothing else of the gate, nor
		// its chapters and picture area, keeps it
		waiting := g.OnlyCaptionsUnknown()
		if waiting {
			unshown, err := Unshown(ctx, r.pool, rt.src.ItemID, rt.src.ID)
			if err != nil {
				return err
			}
			waiting = unshown == ""
		}
		if err := MarkCaptionsWaiting(ctx, r.pool, rt.src, waiting); err != nil {
			return err
		}
		if why != "" {
			s := rt.src
			if err := r.hold(ctx, rt, why); errors.Is(err, errCalledOff) {
				rt.src = nil
				return nil
			} else if err != nil {
				return err
			}
			if len(g.Labels) > 0 {
				// that an admin sees what to correct, if a label is right
				r.keep(Kept{SourceID: s.ID, ItemID: s.ItemID, For: KeptLabel, Why: strings.Join(g.Labels, "; ")})
			}
			if strings.HasPrefix(why, CaptionsUnknown) {
				// a read of them, the captions backfill's, releases it
				r.keep(Kept{SourceID: s.ID, ItemID: s.ItemID, For: KeptCaptions, Why: why})
			}
			rt.src = nil
			return errHeld
		}
	}
	// what a package can't show keeps it until it is known
	if why, err := Unshown(ctx, r.pool, rt.src.ItemID, rt.src.ID); err != nil {
		return err
	} else if why != "" {
		if rt.src.State == SourceRetiring {
			err := r.callOff(ctx, rt, why)
			rt.src = nil
			return err
		}
		rt.why, rt.src = why, nil
		return nil
	}
	if rt.src.State == SourcePresent {
		claimed, err := r.claim(ctx, p, now, rt)
		if err == nil && !claimed {
			rt.why, err = r.unclaimed(ctx, rt.src.ID, ver.ID)
		}
		if err != nil || !claimed {
			rt.src = nil
			return err
		}
	} else if rt.src.RetireEventID == nil || rt.src.RetireEventAt == nil {
		return r.fail(ctx, rt, "its retirement was claimed without its event's id and moment; nothing is deleted")
	}
	s := rt.src
	if s.ArrivalPath == nil {
		return r.fail(ctx, rt, "the catalog does not say where the original lies; nothing is deleted")
	}
	if _, err := r.originalRootOf(p, rt, *s.ArrivalPath); err != nil {
		return r.fail(ctx, rt, err.Error()+"; nothing is deleted")
	}
	if err := isRecordedOriginal(*s.ArrivalPath, s.SizeBytes, s.QH1); err != nil {
		return r.fail(ctx, rt, err.Error())
	}
	if why, err := r.heldElsewhere(ctx, rt, *s.ArrivalPath); err != nil {
		return err
	} else if why != "" {
		return r.fail(ctx, rt, "the original "+*s.ArrivalPath+" stays: "+why)
	}
	if rt.record, err = VerifySource(SourceDir(rt.itemDir, s.ID)); err != nil {
		return r.fail(ctx, rt, fmt.Sprintf("the source's record does not verify: %v; the original is kept", err))
	}
	if rt.sidecars, err = r.sidecarsOf(ctx, rt, true); err != nil {
		return r.fail(ctx, rt, err.Error())
	}
	level, err := r.verify(ctx, set, now, rt.ver, rt.clock)
	if err != nil {
		return r.fail(ctx, rt, fmt.Sprintf("version %s does not verify (%s): %v; the original is kept", rt.ver.ID, level, err))
	}
	if err := r.readOriginal(ctx, rt, *s.ArrivalPath); err != nil {
		return r.originalKept(ctx, rt, err)
	}
	rt.checked = true
	if why, err := r.calledOff(ctx, rt); err != nil {
		return err
	} else if why != "" {
		err := r.callOff(ctx, rt, why)
		rt.src = nil
		return err
	}
	g, err := r.gateOf(ctx, rt.itemDir, rt.ver.ID, s)
	rt.codes = g.keepsFor()
	switch {
	case err != nil:
		return r.fail(ctx, rt, fmt.Sprintf("the deletion gate cannot be read: %v; the original is kept", err))
	case g.Unknown != "":
		return r.fail(ctx, rt, g.Unknown+"; the original is kept")
	case len(g.Beyond()) > 0:
		return r.fail(ctx, rt, SpecHeldOf(g)+"; the original is kept")
	}
	rt.accepted = g.Accepts()
	if err := r.claimedStill(ctx, rt); err != nil {
		return err
	}
	reason := rt.auth.Reason
	recording()
	if _, err := WriteEvent(rt.itemDir, Event{ID: *s.RetireEventID, At: *s.RetireEventAt, By: rt.auth.By,
		Kind: EventOriginalDeleted, VersionID: rt.ver.ID, SourceID: s.ID, Reason: &reason, Accepted: rt.accepted,
		CaptionsRead: CaptionsReadOf(g.read)}); err != nil {
		return r.unrecorded(ctx, rt, err)
	}
	rt.by = rt.auth.By
	return nil
}

// unclaimed says why the present source sourceID was not claimed for its
// retirement from the version versionID: it is not present any more, the
// title is held, the version is no complete one that holds it, or a step
// reads the original again.
func (r *Retirer) unclaimed(ctx context.Context, sourceID, versionID string) (string, error) {
	var state string
	var held, holds, busy bool
	err := r.pool.QueryRow(ctx, `SELECT s.state, COALESCE(i.retirehold, false),
			EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v
				WHERE v.id = $2 AND v.item_id = s.item_id AND v.state = 'complete' AND s.id = ANY(v.sourceids)),
			NOT `+originalStepsOver("s.item_id", "$3")+`
		FROM com_nalet_katalog_itemsources s LEFT JOIN com_nalet_katalog_items i ON i.id = s.item_id
		WHERE s.id = $1`, sourceID, versionID, processing.OriginalSteps).Scan(&state, &held, &holds, &busy)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "the original is no original of the title any more", nil
	case err != nil:
		return "", err
	case state != SourcePresent:
		return "the original is " + state + " meanwhile", nil
	case held:
		return "the title holds its originals (holdOriginal)", nil
	case !holds:
		return "its version " + versionID + " is no complete one of it any more", nil
	case busy:
		return "the title's pipeline reads its original again", nil
	}
	return "its retirement could not be claimed", nil
}

// surroundLost reports whether the package of the version vid lacks the
// surround the source sid had (owner decision 2026-10-07), from the essences
// of their records, as the deletion gate reads them (the package's counts
// its 5.1 companions): the source had surround and the package has none, or
// the package carries fewer channels than a 5.1 companion of the source's
// would (a 7.1 source's 5.1 is enough, a 5.1 source's stereo is not).
func surroundLost(itemDir, vid, sid string) (bool, error) {
	src, err := Essence(filepath.Join(SourceDir(itemDir, sid), "source.json"))
	if err != nil {
		return false, err
	}
	pkg, err := Essence(filepath.Join(VersionDir(itemDir, vid), PackageFile))
	if err != nil {
		return false, err
	}
	return SurroundLost(src, pkg), nil
}

// SurroundExpected reports whether the packager makes a 5.1 companion of a
// surround track, as it reported its rules last (com_nalet_katalog_workerrules,
// PUT /api/analyze/rules/packager): its surroundAudio is a codec, neither off
// nor empty. Only then does a package without the source's surround lack
// what the packager makes, and keep its original (surroundLost): a packager
// that makes stereo alone makes no 5.1 of any title, so its package of a
// surround source lacks nothing processing it again would add. A packager
// that reported no rules yet, or a catalog without the table, is taken to
// make one, as before packagers reported their rules.
func SurroundExpected(ctx context.Context, q Querier) (bool, error) {
	var codec *string
	err := q.QueryRow(ctx, `SELECT rules->>'surroundAudio' FROM com_nalet_katalog_workerrules WHERE worker = 'packager'`).
		Scan(&codec)
	switch {
	case errors.Is(err, pgx.ErrNoRows), isUndefinedTable(err):
		return true, nil
	case err != nil:
		return false, err
	case codec == nil:
		return true, nil
	}
	c := strings.ToLower(strings.TrimSpace(*codec))
	return c != "" && c != "off", nil
}

// SurroundLost reports whether a package whose essence is pkg lacks the
// surround of the source whose essence is src, as surroundLost reads the
// two records: the source had surround and the package has none, or the
// package carries fewer channels than a 5.1 companion of the source's would.
func SurroundLost(src, pkg Doc) bool {
	srcSurround, _ := src.Get("surround")
	pkgSurround, _ := pkg.Get("surround")
	if truthy(srcSurround) && !truthy(pkgSurround) {
		return true
	}
	had, _ := src.Get("maxAudioChannels")
	kept, _ := pkg.Get("maxAudioChannels")
	n, ok := toFloat(had)
	k, _ := toFloat(kept)
	return ok && n > 2 && k < min(n, 6)
}

// hold keeps the original of rt, whose version's package lacks what it must
// carry before the original goes (why: its surround, SurroundHeld, or more
// than the spec drops, SpecHeld): the source stays present (a claimed one is present again, an
// event folder begun goes), saying why, and the retire step waits: failed,
// with no retry of its own, held for the version (heldFor). The job looks at
// the original again once another version of the title is complete, or, of one
// held for missing numbers alone, once one of its packages changes (refilled),
// and an admin's retry of the step has it look now. A hold is not written where a read of the original landed since
// the gate was read and the gate says otherwise now (errCalledOff): the next pass
// looks again.
func (r *Retirer) hold(ctx context.Context, rt *retirement, why string) error {
	if away := r.wasAway(ctx, rt); away != "" { // what could not be read then is no reason to keep it
		return r.wait(ctx, rt, away)
	}
	s := rt.src
	rt.why = why
	_, begun, err := r.eventOf(rt)
	if err != nil {
		return r.failed(ctx, rt, err) // whether an event is recorded can't be told
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, s.ItemID); err != nil {
		return err
	}
	if err := endIdle(ctx, tx, r.limits.idle); err != nil {
		return err
	}
	if beforeHeld != nil {
		beforeHeld()
	}
	if why != SurroundHeld {
		// a read or a scan of the original may have landed since the gate was
		// read, its release finding no hold to let go: read it again, under the
		// item's lock the report takes too (captions.Record). Where one did and
		// the gate says otherwise now, the hold is not written
		facts, err := FactsOf(ctx, tx, s)
		if err != nil {
			return err
		}
		g, err := ReadGateWith(rt.itemDir, rt.ver.ID, facts, s.ID)
		landed := !bytes.Equal(rt.report, reportOf(facts)) && heldWhyOf(g) != why
		// (nor one for want of its closed captions once they are known)
		known := strings.HasPrefix(why, CaptionsUnknown) && !strings.HasPrefix(g.Unknown, CaptionsUnknown)
		if err == nil && (landed || known) {
			return errCalledOff
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET state = 'present', retireeventid = NULL,
			retireeventat = NULL, trashpath = NULL, error = $2, keptfor = COALESCE($3, keptfor), modifiedat = now()
		WHERE id = $1 AND state IN ('present', 'retiring')`, s.ID, clip(why, 500), rt.codes); err != nil {
		return err
	}
	reason := processing.CleanError(why)
	// An original the gate keeps is no end of the step (factquiet): nothing
	// failed.
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemprocessingsteps
			(id, createdat, modifiedat, item_id, step, status, finishedat, attempts, error, details, failures, lasterror,
			 nextretryat, dispatchedat, factquiet)
		VALUES (gen_random_uuid()::varchar, now(), now(), $1, 'retire', 'failed', now(), 0, $2::text, $3::text, 1, $2::text, NULL, NULL,
			statement_timestamp())
		ON CONFLICT (item_id, step) DO UPDATE SET status = 'failed', finishedat = now(), modifiedat = now(),
			error = $2::text, lasterror = $2::text, details = $3::text, nextretryat = NULL, dispatchedat = NULL,
			factquiet = statement_timestamp(),
			failures = CASE WHEN com_nalet_katalog_itemprocessingsteps.status <> 'failed'
				THEN com_nalet_katalog_itemprocessingsteps.failures + 1 ELSE com_nalet_katalog_itemprocessingsteps.failures END`,
		s.ItemID, *reason, HeldDetails(rt.ver.ID)); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if err := r.noteHeld(ctx, s.ID, rt.holdMark()); err != nil {
		return err
	}
	if begun != "" {
		_ = storage.RemoveAll(begun)
	}
	r.say("source:"+s.ID, fmt.Sprintf("original %s of item %s is kept: %s (version %s); it is retired once a version "+
		"whose package carries it is complete", s.ID, s.ItemID, why, rt.ver.ID))
	return nil
}

// versionOf is the complete version that holds the source s; nil when none
// does.
func (r *Retirer) versionOf(ctx context.Context, s *Source) (*Version, error) {
	v, err := Current(ctx, r.pool, s.ItemID)
	if err != nil || v == nil {
		return nil, err
	}
	for _, id := range v.SourceIDs {
		if id == s.ID {
			return v, nil
		}
	}
	return nil, nil
}

// claim is tx A: under the item's lock, the source is retiring if it still
// qualifies, its event's id and moment and its trash noted, and the retire
// step runs.
func (r *Retirer) claim(ctx context.Context, p Paths, now time.Time, rt *retirement) (bool, error) {
	s := rt.src
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, s.ItemID); err != nil {
		return false, err
	}
	at := now.Truncate(time.Second)
	id := NewID()
	trash := p.TrashDir(at, s.ID)
	claimed, err := sourceRow(ctx, tx, `UPDATE com_nalet_katalog_itemsources s SET state = 'retiring', retireeventid = $2,
			retireeventat = $3, trashpath = $4, error = NULL, modifiedat = now()
		WHERE s.id = $1 AND s.state = 'present'
		  AND NOT COALESCE((SELECT retirehold FROM com_nalet_katalog_items i WHERE i.id = s.item_id), true)
		  AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v
			WHERE v.id = $5 AND v.item_id = s.item_id AND v.state = 'complete' AND s.id = ANY(v.sourceids))
		  AND `+originalStepsOver("s.item_id", "$6")+`
		RETURNING `+sourceCols, s.ID, id, at, trash, rt.ver.ID, processing.OriginalSteps)
	if err != nil || claimed == nil {
		return false, err
	}
	if err := r.steps.UpsertIn(ctx, tx, s.ItemID, processing.StepRetire, processing.StatusInProgress, nil, nil); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	rt.src = claimed
	return true, nil
}

// verify checks the version's chain at the level the settings ask for, and
// notes it: full, unless a full verification within library.verify.maxAge
// did that (the migration hashed every byte), when the chain does. clock gives it
// the time its package takes.
func (r *Retirer) verify(ctx context.Context, set Settings, now time.Time, v *Version, clock *patience) (string, error) {
	level := set.Verify
	if level == VerifyFull && v.VerifiedLevel != nil && *v.VerifiedLevel == VerifyFull && v.VerifiedAt != nil &&
		!v.VerifiedAt.Before(now.Add(-set.VerifyMaxAge)) {
		level = VerifyChain
	}
	// a version whose last check failed is read whole, whatever the setting
	// says, and noted as of when that reading began
	failed, err := failedVersion(ctx, r.pool, v.ID)
	if err != nil {
		return level, err
	}
	at := now
	if failed {
		level, at = VerifyFull, r.now()
	}
	dir := deref(v.Dir)
	if dir == "" {
		return level, errors.New("the catalog does not say where its folder is")
	}
	if level == VerifyFull {
		clock.reads(bytesOf(dir))
	}
	began := time.Now()
	c, err := verifyVersion(ctx, dir, level == VerifyFull)
	clock.reads(0)
	if err != nil {
		if level == VerifyFull {
			KeepCheck(ctx, r.pool, PathsOf(r.cfg), v.ID, dir, deref(v.PackageID), began, r.now(), err)
		}
		return level, err
	}
	if c.Pending {
		// nothing proves a byte of the package yet: the original is what
		// would tell a damaged one, and it is not deleted on a count
		return level, ErrChecksumsPending
	}
	if level == VerifyFull {
		if f := AnotherPackage(c, v.PackageID); f != nil {
			KeepFailure(ctx, r.pool, v.ID, dir, deref(v.PackageID), r.now(), f)
			return level, errors.New(f.Sentence)
		}
	}
	// A chain verified keeps a full verification within its age as it is.
	_, err = r.pool.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET verifiedat = $2::timestamptz, verifiedlevel = $3::text,
			modifiedat = now()
		WHERE id = $1 AND NOT ($3::text = 'chain' AND verifiedlevel = 'full'
			AND verifiedat >= $2::timestamptz - make_interval(secs => $4::float8))`,
		v.ID, at, level, set.VerifyMaxAge.Seconds())
	return level, err
}

// verifyVersion is VerifyVersionContext (a test's own, of a slow disk).
var verifyVersion = VerifyVersionContext

// isRecordedOriginal checks that the file at path is the original as it
// was recorded: its size and its quick hash.
func isRecordedOriginal(path string, size int64, qh1 *string) error {
	fi, err := storage.Lstat(path)
	if err != nil {
		return fmt.Errorf("the original changed since it was recorded: %s cannot be read (%v); nothing is deleted", path, err)
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("the original changed since it was recorded: %s is no file; nothing is deleted", path)
	}
	if qh1 == nil {
		return fmt.Errorf("the original %s was recorded without its quick hash, so it cannot be told from another; nothing is deleted", path)
	}
	gotSize, got, err := QH1(path)
	if err != nil {
		return fmt.Errorf("the original changed since it was recorded: %s cannot be read (%v); nothing is deleted", path, err)
	}
	if gotSize != size || got != *qh1 {
		return fmt.Errorf("the original changed since it was recorded: %s is %d bytes with quick hash %s, recorded %d bytes with %s; nothing is deleted",
			path, gotSize, got, size, *qh1)
	}
	return nil
}

// readSourceRecord reads source.json of the source folder dir.
func readSourceRecord(dir string) (Doc, error) {
	b, err := storage.ReadFile(filepath.Join(dir, "source.json"))
	if err != nil {
		return nil, err
	}
	d, err := DecodeDoc(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "source.json"), err)
	}
	return d, nil
}

// VerifySource checks a source's record, sources/<sourceId>/: its
// checksums.sha256 lists source.json and every file beside it (the probe,
// the copies of the sidecars), each of the hash it lists. It answers
// source.json.
func VerifySource(dir string) (Doc, error) {
	listed, err := ReadChecksums(filepath.Join(dir, SumsFile))
	if err != nil {
		return nil, broken(filepath.Join(dir, SumsFile), "%v", err)
	}
	if _, ok := listed["source.json"]; !ok {
		return nil, broken(filepath.Join(dir, SumsFile), "it does not list source.json")
	}
	entries, err := storage.ReadDir(dir)
	if err != nil {
		return nil, broken(dir, "%v", err)
	}
	present := 0
	for _, e := range entries {
		if e.Name() == SumsFile || osArtefacts.MatchString(e.Name()) {
			continue
		}
		if _, ok := listed[e.Name()]; !ok {
			return nil, broken(filepath.Join(dir, e.Name()), "it is not listed in checksums.sha256")
		}
		present++
	}
	for name, want := range listed {
		path := filepath.Join(dir, filepath.FromSlash(name))
		got, _, err := SHA256File(path)
		if err != nil {
			return nil, broken(path, "%v", err)
		}
		if got != want {
			return nil, broken(path, "its hash is sha256:%s, and checksums.sha256 lists %s", got, want)
		}
	}
	if present != len(listed) {
		return nil, broken(filepath.Join(dir, SumsFile), "it lists %d files, and %d are there", len(listed), present)
	}
	return readSourceRecord(dir)
}

// recordSidecar is a file a source's record lists as copied from beside its
// original: its copy, the name it had there (a record from before names it;
// one now keeps no name of where a file came from), and its content's
// sha256 (hex).
type recordSidecar struct{ file, originalName, sha256 string }

// recordSidecars are the sidecars[] of a source's record.
func recordSidecars(record Doc) []recordSidecar {
	v, _ := record.Get("sidecars")
	list, _ := v.([]any)
	var out []recordSidecar
	for _, e := range list {
		d, ok := e.(Doc)
		if !ok {
			continue
		}
		out = append(out, recordSidecar{file: str(d, "file"), originalName: str(d, "originalName"),
			sha256: strings.TrimPrefix(str(d, "sha256"), "sha256:")})
	}
	return out
}

// mappedSidecar is how the packager made a rendition of a sidecar
// (itemsources.sidecars): the subtitle row, and the rendition's file
// relative to the version's folder.
type mappedSidecar struct {
	SubtitleAssetID string `json:"subtitleAssetId"`
	Rendition       string `json:"rendition"`
	Path            string `json:"path"`
}

// sidecarsOf are the files that go with the original of rt: the subtitle
// rows of its sidecars (those the packager mapped, those beside it named as
// it is, where it arrived, and those of a file whose bytes its record keeps
// a copy of, wherever it lies outside the record and beside no other
// original of the item), each with what it points at once the original is
// gone (the copy its record keeps of one the package did not map: by the
// name it had, as a record from before names it, else by its content), and
// the other files its record lists as copied from beside it. A subtitle file
// beside it that neither the package nor the record holds is refused before
// the event is recorded (strict): deleting it would lose it. Once the event
// is recorded the deletion goes on, and such a file stays where it is.
func (r *Retirer) sidecarsOf(ctx context.Context, rt *retirement, strict bool) ([]sidecar, error) {
	s := rt.src
	mapped := map[string]mappedSidecar{}
	if len(s.Sidecars) > 0 {
		var list []mappedSidecar
		if err := json.Unmarshal(s.Sidecars, &list); err != nil {
			return nil, &sidecarRefused{fmt.Sprintf("the catalog's map of the sidecars of source %s cannot be read: %v", s.ID, err)}
		}
		for _, m := range list {
			mapped[m.SubtitleAssetID] = m
		}
	}
	copies := recordSidecars(rt.record)
	copyOf := map[string]string{}
	byContent := map[string][]string{}
	for _, c := range copies {
		if c.originalName != "" && c.file != "" {
			copyOf[c.originalName] = c.file
		}
		if c.sha256 != "" && c.file != "" {
			byContent[c.sha256] = append(byContent[c.sha256], c.file)
		}
	}
	// copied is the record's copy of the file at path, by its content: read
	// where it lies, or, once a pass that stopped short moved it, in the
	// trash.
	copied := func(path string) string {
		digest, _, err := SHA256File(path)
		if err != nil {
			var in string
			if in, err = rt.aside(PathsOf(r.cfg)).find(filepath.Base(path), nil); err == nil && in != "" {
				digest, _, err = SHA256File(in)
			}
		}
		if err != nil || len(byContent[digest]) == 0 {
			return ""
		}
		c := byContent[digest][0]
		byContent[digest] = byContent[digest][1:]
		return c
	}
	p := PathsOf(r.cfg)
	original := p.ArrivalOf(s)
	others, err := r.othersArrivals(ctx, s)
	if err != nil {
		return nil, err
	}
	rows, err := r.pool.Query(ctx, `SELECT id, path FROM com_nalet_katalog_subtitleassets WHERE item_id = $1 ORDER BY id`, s.ItemID)
	if err != nil {
		return nil, err
	}
	// all of them before any file is read: a disk that hangs holds no connection
	type subtitle struct{ id, path string }
	subtitles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (s subtitle, err error) {
		return s, row.Scan(&s.id, &s.path)
	})
	if err != nil {
		return nil, err
	}
	var out []sidecar
	seen := map[string]bool{}
	for _, sub := range subtitles {
		id, path := sub.id, sub.path
		m, isMapped := mapped[id]
		beside := original != "" && besideOriginal(original, path)
		var kept string // the record's copy of a file the package did not map
		switch {
		case isMapped:
		case beside:
			if kept = copyOf[filepath.Base(path)]; kept == "" {
				kept = copied(path)
			}
		case !p.InRecord(path) && !besideAny(others, path):
			// One of its files wherever it lies, as its record keeps the
			// bytes of it: an original that went into its version's
			// folder left no name to find its files beside.
			kept = copied(path)
		}
		if !isMapped && !beside && kept == "" {
			continue
		}
		sc := sidecar{path: path, asset: id}
		switch {
		case isMapped:
			if rt.ver == nil || deref(rt.ver.Dir) == "" {
				return nil, &sidecarRefused{fmt.Sprintf("the version of the rendition of the subtitle file %s has no folder", path)}
			}
			sc.to, sc.webvtt = filepath.Join(deref(rt.ver.Dir), filepath.FromSlash(m.Path)), true
		case kept != "":
			sc.to = filepath.Join(rt.itemDir, filepath.FromSlash(kept))
		case !strict:
			continue
		default:
			return nil, &sidecarRefused{fmt.Sprintf("the subtitle file %s beside the original is in neither the package of "+
				"version %s nor the source's record (it was paired after packaging): deleting the original would lose it; "+
				"package the title again to keep it, then the original is deleted", path, versionIDOf(rt.ver))}
		}
		seen[filepath.Clean(path)] = true
		out = append(out, sc)
	}
	if original != "" {
		for _, c := range copies {
			if c.originalName == "" || strings.ContainsAny(c.originalName, `/\`) {
				continue
			}
			path := filepath.Join(filepath.Dir(original), c.originalName)
			if !seen[path] {
				seen[path] = true
				out = append(out, sidecar{path: path})
			}
		}
	}
	for i := range out {
		if out[i].kept, err = r.namedElsewhere(ctx, s, out[i].path); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// namedElsewhere reports whether a row of another item than the source s's
// names the file at path (a subtitle, a playback asset), or another source
// does (its original): a sidecar it is stays where it is.
func (r *Retirer) namedElsewhere(ctx context.Context, s *Source, path string) (bool, error) {
	var named bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_subtitleassets WHERE path = $1 AND item_id <> $2)
		OR EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets WHERE path = $1 AND item_id <> $2)
		OR EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources WHERE arrivalpath = $1 AND id <> $3)`,
		filepath.Clean(path), s.ItemID, s.ID).Scan(&named)
	return named, err
}

// sidecarRefused is why the files that go with an original can't be told, or
// one of them would be lost with it: what the records say, no failure of the
// catalog's.
type sidecarRefused struct{ msg string }

func (e *sidecarRefused) Error() string { return e.msg }

// othersArrivals are where the item's other originals that are there
// arrived (present, being retired, or superseded): the files beside one of
// them are its own, never the source s's.
func (r *Retirer) othersArrivals(ctx context.Context, s *Source) ([]string, error) {
	sources, err := SourcesOf(ctx, r.pool, s.ItemID)
	if err != nil {
		return nil, err
	}
	p := PathsOf(r.cfg)
	var out []string
	for _, o := range sources {
		if o.ID == s.ID || (o.State != SourcePresent && o.State != SourceRetiring && o.State != SourceSuperseded) {
			continue
		}
		if at := p.ArrivalOf(o); at != "" {
			out = append(out, at)
		}
	}
	return out, nil
}

// besideAny reports whether the file at path lies beside one of originals,
// named as it is.
func besideAny(originals []string, path string) bool {
	for _, o := range originals {
		if besideOriginal(o, path) {
			return true
		}
	}
	return false
}

func versionIDOf(v *Version) string {
	if v == nil {
		return "none"
	}
	return v.ID
}

// besideOriginal reports whether the file at path lies beside the original
// and is named as it is (Film.srt, Film.en.srt beside Film.mkv): one of its
// sidecars, as the scanner pairs them.
func besideOriginal(original, path string) bool {
	original, path = filepath.Clean(original), filepath.Clean(path)
	if filepath.Dir(original) != filepath.Dir(path) || original == path {
		return false
	}
	stem := strings.ToLower(strings.TrimSuffix(filepath.Base(original), filepath.Ext(original)))
	return strings.HasPrefix(strings.ToLower(filepath.Base(path)), stem+".")
}

// rootOf is the root the original at path lies under, which the job prunes
// emptied folders up to: the arrivals' (ARRIVALS_ROOT), the extras' arrivals
// (EXTRAS_ROOT) or the media root before the library (NFS_ROOT). It deletes
// nothing anywhere else, nor in the record.
func (r *Retirer) rootOf(p Paths, path string) (string, error) {
	p = p.Holding(path)
	for _, root := range []string{p.Arrivals, p.Extras, r.cfg.NFSRoot, r.cfg.Roots(false).Extras} {
		if Within(root, path) && !p.InRecord(path) {
			return filepath.Clean(root), nil
		}
	}
	return "", fmt.Errorf("%s lies outside the arrivals (ARRIVALS_ROOT, EXTRAS_ROOT) and the media root (NFS_ROOT): "+
		"the retire job deletes nothing there", path)
}

// originalRootOf is rootOf of a file of the retirement rt, which may also be
// its original in its version's folder (directly in versions/<versionId>/ of
// its item's folder, named as the library names an original): that folder
// is its root, which stays, as nothing is pruned in the record.
func (r *Retirer) originalRootOf(p Paths, rt *retirement, path string) (string, error) {
	if _, ok := VersionFolderOf(rt.itemDir, path); ok && IsOriginalName(filepath.Base(path)) {
		return filepath.Dir(filepath.Clean(path)), nil
	}
	return r.rootOf(p, path)
}

// youngLook is how long a retirement goes on with what it saw of the catalog's
// files: it may verify a version for hours between its two questions.
const youngLook = time.Minute

// lookFor is the look at the catalog's files the retirement rt has, another one
// once it is old.
func (r *Retirer) lookFor(ctx context.Context, rt *retirement) (*Look, error) {
	if rt.look == nil || time.Since(rt.look.begun) > youngLook {
		var err error
		if rt.look, err = r.lookOf(ctx); err != nil {
			return nil, err
		}
	}
	return rt.look, nil
}

// lookOf is a look at the catalog's files (LookOf).
func (r *Retirer) lookOf(ctx context.Context) (*Look, error) {
	l, err := LookOf(ctx, r.pool, r.cfg)
	if err != nil {
		return nil, err
	}
	l.Idle = r.limits.idle
	if r.fileWait > 0 {
		l.Wait = r.fileWait
	}
	return l, nil
}

// owns tells the rows that name the original of rt, at path, as its own: its
// source's, and its title's asset of it, which is given its record once it is
// gone. A superseded original is its title's file no more.
func (rt *retirement) owns(path string) func(Holder) bool {
	return func(h Holder) bool {
		return h.Kind == HolderOriginal && h.ID == rt.src.ID || rt.superseded == "" && h.Kind == HolderAsset &&
			h.Item == rt.src.ItemID && filepath.Clean(h.Path) == filepath.Clean(path)
	}
}

// besides tells the rows of the title of rt that name the subtitle file at path,
// beside its original, which are given its copy.
func (rt *retirement) besides(path string) func(Holder) bool {
	return func(h Holder) bool {
		return h.Kind == HolderSubtitle && h.Item == rt.src.ItemID && filepath.Clean(h.Path) == filepath.Clean(path)
	}
}

// heldElsewhere says what of the catalog but its own rows has the original of
// rt, at path, or what of it cannot be told, "" when nothing does.
func (r *Retirer) heldElsewhere(ctx context.Context, rt *retirement, path string) (string, error) {
	look, err := r.lookFor(ctx, rt)
	if err != nil {
		return "", err
	}
	g, err := GoingAt(path, rt.owns(path))
	if err != nil {
		return "", err
	}
	hold := look.Ask(ctx, r.pool, g)[0]
	return hold.Why, hold.Unread
}

// takeAway has remove take the file at path from its place unless something of
// the catalog but the rows own tells reaches it, as look sees it: why says what,
// or what cannot be told. The file at stays, which has its content after, has to
// be there right before it goes. first is given the transaction it goes in
// (Going.First), nil for none.
func (r *Retirer) takeAway(ctx context.Context, look *Look, path, stays string, own func(Holder) bool,
	first func(context.Context, pgx.Tx) error, remove func() error) (Hold, error) {
	g, err := GoingAt(path, own)
	if err != nil {
		return Hold{}, err
	}
	g.First = first
	g.Still = func() error {
		if !statOK(stays) {
			return fmt.Errorf("what stays in its place is not there: %s", stays)
		}
		return nil
	}
	hold, err := look.Delete(ctx, r.pool, g, remove)
	if errors.Is(err, os.ErrNotExist) {
		return Hold{}, nil // gone meanwhile
	}
	return hold, err
}

// kept is an original that stays where it is once its event says that it goes:
// something of the catalog holds it, or what it goes for is not there.
type kept struct{ msg string }

func (e *kept) Error() string { return e.msg }

// notGone fails the retirement rt, whose files could not go for err, or calls
// it off (off), which is no failure. What of it lies in the trash is put back
// first (backWith). Of an original that stays (kept, off) the record does not say
// that it was deleted: the event is taken back then, by its checksums, so that a
// stop here leaves one begun and not recorded, and the source is what it was
// before. One whose claim is another's now (notOurs) is left as it is.
func (r *Retirer) notGone(ctx context.Context, rt *retirement, err error) error {
	err = r.backWith(ctx, rt, err)
	if theirs := new(retireFailed); errors.As(err, &theirs) {
		return err
	}
	var stays *kept
	var called *off
	if (errors.As(err, &stays) || errors.As(err, &called)) && ctx.Err() == nil {
		recorded, _, found := r.eventOf(rt)
		if found == nil && recorded != "" {
			found = storage.Remove(filepath.Join(recorded, SumsFile))
		}
		if found != nil {
			return r.fail(ctx, rt, fmt.Sprintf("%v; and its event could not be taken back: %v", err, found))
		}
		if called != nil {
			return r.callOff(ctx, rt, called.why)
		}
	}
	return r.failed(ctx, rt, err)
}

// deleteFiles moves the original of rt and its sidecars into its trash, whatever
// the trash's grace is (retire_move.go), and notes the folders to prune once their
// deletion is noted. An original in the trash already (locate) is not moved again;
// one that is nowhere has to be certainly gone (left). One something else of the
// catalog reaches stays (Look): the original's retirement fails for it (kept), a
// sidecar's does not. The original is the first to go: where it stays, all of it
// does. Right before it goes the disk and the catalog are asked once more
// (standing.changed, lastAsk), and right after each file went again (goesStill):
// its caller puts back what went where that says no (notGone).
func (r *Retirer) deleteFiles(ctx context.Context, p Paths, rt *retirement) error {
	s := rt.src
	original := deref(s.ArrivalPath)
	if original == "" {
		return r.left(ctx, p, rt)
	}
	a := rt.aside(p)
	rt.went, rt.pruned = map[string]string{}, map[string]string{}
	files := []string{original}
	copies := map[string]string{} // where the content of each sidecar is after
	for _, sc := range rt.sidecars {
		if !sc.kept {
			files = append(files, sc.path)
			copies[sc.path] = sc.to
		}
	}
	for _, f := range files {
		root, err := r.originalRootOf(p, rt, f)
		if err != nil {
			if f == original {
				return &kept{err.Error()}
			}
			continue // a sidecar elsewhere stays where it is
		}
		rt.pruned[filepath.Dir(f)] = root
		if f == original && rt.movedAway() {
			if !sameLook(rt.at, rt.seen) {
				return &unanswered{msg: fmt.Sprintf("original in the trash: %s; changed since it was read", rt.at)}
			}
			continue
		}
		fi, err := storage.Lstat(f)
		if NotThere(err) {
			if f == original {
				if err := r.left(ctx, p, rt); err != nil {
					return err
				}
			}
			continue
		}
		if err != nil {
			return notReady(f, err)
		}
		if !fi.Mode().IsRegular() {
			if f == original {
				return &kept{fmt.Sprintf("the original %s is no file of its own (a link, a folder): it is not deleted", f)}
			}
			continue
		}
		if f == original {
			// its identity again, right before it is moved, on every path that
			// comes here (a retirement resumed from its event, a superseded
			// original's): a file put in its place since it was checked is not
			// the original
			if err := isRecordedOriginal(f, s.SizeBytes, s.QH1); err != nil {
				return &kept{err.Error()}
			}
		}
		moved := ""
		own := rt.besides(f)
		if f == original {
			own = rt.owns(f)
		}
		look, err := r.lookFor(ctx, rt)
		if err != nil {
			return err
		}
		stays := copies[f]
		if stays == "" { // the package of the title's version that plays
			ver, err := Current(ctx, r.pool, s.ItemID)
			if err != nil {
				return err
			}
			if ver == nil || deref(ver.Dir) == "" {
				if why := f + " stays: the title has no complete version"; f == original {
					return &kept{why}
				} else {
					return errors.New(why)
				}
			}
			stays = filepath.Join(*ver.Dir, PackageFile)
		}
		// each goes under its title's lock, which whoever has another version of
		// the title complete takes
		var in pgx.Tx
		first := func(ctx context.Context, tx pgx.Tx) error {
			in = tx
			return LockItem(ctx, tx, s.ItemID)
		}
		if f == original && beforeOriginalMove != nil {
			beforeOriginalMove()
		}
		move := newMove()
		if f == original {
			if move, err = r.noteMove(ctx, p, rt); err != nil {
				return err
			}
		}
		another := false // than the file seen went
		hold, err := r.takeAway(ctx, look, f, stays, own, first, func() error {
			if f == original {
				// one mayGo didn't read (it couldn't be told for the one recorded
				// a moment ago) is none it asked anything of
				if !sameLook(f, rt.seen) {
					return &kept{fmt.Sprintf("the original %s stays: original on the disk: changed since it was read", f)}
				}
				if rt.stood.changed("") {
					return &kept{fmt.Sprintf("the original %s stays: package on the disk: changed since it was read", f)}
				}
				if err := r.lastAsk(ctx, in, rt); err != nil {
					return err
				}
			}
			to, err := a.take(f, move)
			if errors.Is(err, os.ErrNotExist) {
				return nil // moved meanwhile, by whoever finishes the same retirement
			}
			if err != nil {
				return fmt.Errorf("%s cannot be moved into the trash: %v", f, err)
			}
			moved = to
			moveStep(stepMoved, f)
			if f == original {
				rt.at = to
			} else {
				rt.went[f] = to
				another = !sameMoved(to, fi)
			}
			if rt.at == "" { // gone before: what is beside it goes with it
				err = r.claimedIn(ctx, in, rt)
			} else {
				err = r.goesStill(ctx, in, rt)
			}
			if err == nil {
				moveStep(stepAsked, f)
			}
			return err
		})
		if another { // whatever became of the original, it is not its own
			delete(rt.went, f)
			if back := putIn(moved, f, root); back != nil {
				return &unanswered{fmt.Sprintf("%s, beside the original, changed meanwhile; it lies in the trash: %s: %v", f, moved, back),
					errors.Is(back, errNoLink)}
			}
			hold, moved = Hold{Why: "it changed meanwhile"}, ""
		}
		if moved == "" {
			a.clean()
		}
		switch {
		case err != nil:
			return err
		case hold.Unread != nil && f == original:
			return fmt.Errorf("the original %s stays: %s", f, hold.Why) // asked again by the next pass
		case hold.Why != "" && f == original:
			return &kept{fmt.Sprintf("the original %s stays: %s", f, hold.Why)}
		case hold.Why != "":
			r.say("beside:"+f, fmt.Sprintf("%s, beside the original %s of item %s, stays: %s", f, s.ID, s.ItemID, hold.Why))
		}
		if moved == "" && f == original {
			rt.at = ""
			if err := r.left(ctx, p, rt); err != nil {
				return err
			}
		}
	}
	return nil
}

// beforeOriginalMove is a test's seam: called once every question of an original
// is answered, before the transaction it is moved in begins; nil in the service.
var beforeOriginalMove func()

// mayGo asks right before the files of rt move, on every path that comes to it
// (a retirement resumed from its event among them), whether its original may
// go still; what keeps it is a kept, or an off where it is called off: asked
// first, and again once everything is read. One in the trash, moved by a pass that
// stopped before its deletion was noted, is asked the same. One that is nowhere, or
// not the one recorded, is deleteFiles' to tell.
func (r *Retirer) mayGo(ctx context.Context, set Settings, rt *retirement) error {
	original := deref(rt.src.ArrivalPath)
	if err := r.locate(rt); err != nil {
		return err
	}
	if rt.at == "" {
		// a file that took its place right before it was moved, and went for it
		in, err := rt.aside(PathsOf(r.cfg)).unasked(filepath.Base(original))
		if err != nil || in == "" {
			return err
		}
		rt.at = in
		return &kept{fmt.Sprintf("the original %s stays: original on the disk: changed since it was read", original)}
	}
	if why, err := r.calledOff(ctx, rt); err != nil {
		return err
	} else if why != "" {
		return &off{why}
	}
	if isRecordedOriginal(rt.at, rt.src.SizeBytes, rt.src.QH1) != nil {
		return nil
	}
	if why, err := r.judgedStill(ctx, set, rt); err != nil {
		return err
	} else if why != "" {
		return &kept{fmt.Sprintf("the original %s stays: %s", original, why)}
	}
	// the file and the package that stands for it, on the disk, read whole
	stands := rt.ver
	if rt.superseded != "" {
		var err error
		if stands, err = r.masterOf(ctx, rt.src); err != nil {
			return err
		}
	}
	rt.stands = stands
	facts, err := FactsOf(ctx, r.pool, rt.src)
	if err != nil {
		return err
	}
	dir := VersionDir(rt.itemDir, versionIDOf(stands))
	// looked at before it is read: what goes after it was read is seen by it
	stood, unseen := standingOf(dir)
	pkg, err := readWritten(filepath.Join(dir, PackageFile), true)
	if err != nil {
		return &kept{fmt.Sprintf("the original %s stays: the package record of its version can't be read: %v", original, err)}
	}
	rt.clock.reads(rt.src.SizeBytes + stood.bytes)
	began := time.Now()
	sha := contractBytes(rt.itemDir, rt.src.ID, facts)
	found := askDisk(ctx, rt.at, sha, dir, pkg)
	rt.clock.reads(0)
	if err := ctx.Err(); err != nil {
		return err
	}
	if found.chain != nil && stands != nil {
		KeepCheck(ctx, r.pool, PathsOf(r.cfg), stands.ID, deref(stands.Dir), deref(stands.PackageID), began, r.now(), found.chain)
	}
	// an original that was read and is another keeps that failure too
	if found.differs {
		keepSourceFailure(ctx, r.pool, rt.src, r.now(), &Failure{How: HowHash,
			Sentence: originalSentence(rt.src, "is not the file that was read before")})
	}
	if unseen != nil {
		found.pkg = append(found.pkg, fmt.Sprintf("the package can't be read: %v", unseen))
	}
	if !found.none() {
		r.say("disk:"+rt.src.ID, fmt.Sprintf("original %s of item %s stays: %s", rt.src.ID, rt.src.ItemID, found.all()))
		return &kept{fmt.Sprintf("the original %s stays: %s", original, found.words())}
	}
	r.say("disk:"+rt.src.ID, "")
	// what was said of the title in the hours that took
	if why, err := r.calledOff(ctx, rt); err != nil {
		return err
	} else if why != "" {
		return &off{why}
	}
	rt.seen, rt.stood = found.seen, stood
	return nil
}

// judgedStill asks the deletion gate again of the original of rt, whose event
// is recorded, "" where it lets it go for what the event accepts and nothing
// else: an event may be of an older check, or recorded before something of its
// title changed.
func (r *Retirer) judgedStill(ctx context.Context, set Settings, rt *retirement) (string, error) {
	accepted := []string{}
	if rt.superseded != "" {
		master, err := r.masterOf(ctx, rt.src)
		if err != nil {
			return "", err
		}
		if master == nil {
			return "no complete version of the title made of the file that took its place holds", nil
		}
		said := slices.Clone(rt.accepted)
		recorded, err := Recorded(rt.itemDir, rt.src)
		if err != nil {
			return "", err
		}
		j, err := r.judgeSuperseded(ctx, set, rt, master, recorded)
		rt.codes = j.codes
		if err != nil || j.why != "" {
			return j.why, err
		}
		accepted, rt.accepted = j.accepts, said
	} else {
		if rt.ver == nil {
			return "its event names no version", nil
		}
		if g, err := r.gateOf(ctx, rt.itemDir, rt.ver.ID, rt.src); err != nil {
			return fmt.Sprintf("the deletion gate cannot be read: %v", err), nil
		} else if why := g.Keeps(); why != "" {
			rt.codes = g.keepsFor()
			return why, nil
		} else {
			accepted = g.Accepts()
		}
	}
	if !sameNames(accepted, rt.accepted) {
		return fmt.Sprintf("accepted by its event: %s; not in the package: %s", orNothing(rt.accepted),
			orNothing(accepted)), nil
	}
	return "", nil
}

// sameNames reports whether a and b are the same names, whatever their order.
func sameNames(a, b []string) bool {
	x, y := slices.Clone(a), slices.Clone(b)
	slices.Sort(x)
	slices.Sort(y)
	return slices.Equal(slices.Compact(x), slices.Compact(y))
}

// pruneEmpty removes dir and its parents up to (not) stop while they are
// empty.
func pruneEmpty(dir, stop string) {
	stop = filepath.Clean(stop)
	for dir = filepath.Clean(dir); dir != stop && Within(stop, dir); dir = filepath.Dir(dir) {
		if err := storage.Remove(dir); err != nil {
			return
		}
	}
}

// deleted is tx B: the source is deleted, its playback row an original's in
// its record, its sidecars' rows repointed, and the retire step done,
// saying what the deletion gave up. Of an original in the trash the title is asked
// once more under its lock (goesStill): between its move and here nothing kept it.
// Its trashpath says that it lay in the trash then, and where; of one that was
// nowhere there is none, its error says so (NotInTheTrash), and the purge deletes no
// original of it.
func (r *Retirer) deleted(ctx context.Context, now time.Time, rt *retirement) error {
	err := r.noteDeleted(ctx, now, rt)
	called, stays, later, theirs := new(off), new(kept), new(unanswered), new(retireFailed)
	if err == nil || errors.As(err, &called) || errors.As(err, &stays) || errors.As(err, &later) || errors.As(err, &theirs) {
		return err
	}
	return fmt.Errorf("the catalog could not note the deleted original: %w", err)
}

func (r *Retirer) noteDeleted(ctx context.Context, now time.Time, rt *retirement) error {
	s := rt.src
	gaveUp := rt.accepted
	if rt.superseded != "" && rt.lost != nil {
		gaveUp = rt.lost
	}
	lost, err := json.Marshal(nonNil(gaveUp))
	if err != nil {
		return err
	}
	var trash, says *string
	if rt.movedAway() {
		dir := rt.aside(PathsOf(r.cfg)).trashOfFile(rt.at)
		trash = &dir
	} else {
		nowhere := NotInTheTrash
		says = &nowhere
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockItem(ctx, tx, s.ItemID); err != nil {
		return err
	}
	if rt.movedAway() {
		if err := endIdle(ctx, tx, r.limits.idle); err != nil {
			return err
		}
		if err := r.goesStill(ctx, tx, rt); err != nil {
			return err
		}
	}
	by := rt.by
	if by == "" {
		by = rt.auth.By
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', deletedat = $2, deletedby = $3,
			arrivalpath = NULL, error = $7, lost = $4, trashpath = $6, modifiedat = now()
		WHERE id = $1 AND state = 'retiring' AND arrivalpath IS NOT DISTINCT FROM $5`, s.ID, now, clip(by, 255), lost, s.ArrivalPath, trash, says)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Not retiring any more, or its original elsewhere, as a newer
		// version's packager put it: whoever changed it meanwhile has it, and
		// this retirement is not done.
		state := "gone"
		_ = tx.QueryRow(ctx, `SELECT state FROM com_nalet_katalog_itemsources WHERE id = $1`, s.ID).Scan(&state)
		if state == SourceRetiring {
			return errors.New("the catalog has its original in another place now")
		}
		return r.notOurs(rt, state)
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET isprimary = false, kind = 'original', path = $3, sourceid = $1
		WHERE item_id = $2 AND COALESCE(kind, 'primary') = 'primary'
		  AND (sourceid = $1 OR (sourceid IS NULL AND path = $4))`,
		s.ID, s.ItemID, SourceDir(rt.itemDir, s.ID), deref(s.ArrivalPath)); err != nil {
		return err
	}
	for _, sc := range rt.sidecars {
		if sc.asset == "" {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_subtitleassets SET path = $2,
				format = CASE WHEN $3 THEN 'webvtt' ELSE format END
			WHERE id = $1`, sc.asset, sc.to, sc.webvtt); err != nil {
			return err
		}
	}
	details := "lost: nothing"
	if len(rt.accepted) > 0 {
		details = "lost: " + LossesWords(rt.accepted)
	}
	// A superseded original is no retirement of the title's original: its
	// retire step is the new original's to come.
	if rt.superseded == "" {
		if err := r.steps.UpsertIn(ctx, tx, s.ItemID, processing.StepRetire, processing.StatusDone, nil, &details); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// fail says why the original of rt was not deleted, in its row and in the
// item's retire step, which fails. A claimed source whose event is not
// recorded is present again, its original kept (an event folder begun is
// deleted); one whose event is recorded, and not taken back (notGone), stays
// retiring, and the next pass goes on with it. A superseded original's is
// superseded again, or retiring still, its row alone saying why: its title's
// retire step is left alone. Once ctx ended (a shutdown) it says nothing, and answers
// ctx's error: what failed may be the ending itself, and the source stays as
// a stop leaves it, for the next pass to go on with.
func (r *Retirer) fail(ctx context.Context, rt *retirement, msg string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if away := r.wasAway(ctx, rt); away != "" { // no failure of the title's
		return r.wait(ctx, rt, away)
	}
	s := rt.src
	rt.why = msg
	bg := context.WithoutCancel(ctx)
	// one whose event can't be told of, its disk away, is taken for recorded
	recorded, begun, untold := r.eventOf(rt)
	if untold != nil {
		recorded, begun = "not told", ""
	}
	if _, err := r.pool.Exec(bg, `UPDATE com_nalet_katalog_itemsources SET error = $2, modifiedat = now(),
			keptfor = COALESCE($5, keptfor),
			state = CASE WHEN state = 'retiring' AND NOT $3 THEN $4 ELSE state END,
			retireeventid = CASE WHEN state = 'retiring' AND NOT $3 THEN NULL ELSE retireeventid END,
			retireeventat = CASE WHEN state = 'retiring' AND NOT $3 THEN NULL ELSE retireeventat END,
			trashpath = CASE WHEN state = 'retiring' AND NOT $3 THEN NULL ELSE trashpath END
		WHERE id = $1 AND state IN ($4, 'retiring')`, s.ID, clip(msg, 500), recorded != "", rt.back(), rt.codes); err != nil {
		log.Printf("library: the failure of the retirement of original %s could not be noted: %v", s.ID, err)
	} else if recorded == "" && begun != "" {
		_ = storage.RemoveAll(begun)
	}
	if rt.superseded == "" {
		if err := r.steps.Upsert(bg, s.ItemID, processing.StepRetire, processing.StatusFailed, &msg, nil); err != nil {
			log.Printf("library: the retire step of item %s could not be failed: %v", s.ItemID, err)
		}
	}
	r.say("source:"+s.ID, fmt.Sprintf("original %s of item %s is not deleted: %s", s.ID, s.ItemID, msg))
	return &retireFailed{msg: fmt.Sprintf("original %s of item %s: %s", s.ID, s.ItemID, msg)}
}

// retireFailed is a retirement the retire path refused, saying why (fail):
// what the library and its records say, no error of the catalog's, which
// whoever retires the original may try again. waits says that its disk did not
// answer (wait), and is not to be asked now.
type retireFailed struct {
	msg   string
	waits bool
}

func (e *retireFailed) Error() string { return e.msg }

// clip is s cut to n characters at most.
func clip(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
