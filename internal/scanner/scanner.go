// Package scanner ports the CAP NfsScanner + ScanController scan lifecycle
// (SPEC §2 / 30-integrations). It walks the NFS media root, classifies files by
// extension + path, and upserts com_nalet_katalog_items + a primary
// playbackasset (plus subtitle sidecars), keyed on the absolute
// playbackassets.path. A file the catalog knows as it is writes nothing, and one
// that changed its own size and time alone (met.go): title/sort/year are owned
// by TMDB enrichment and must never be clobbered. A title's trailers and other
// bonus material are no items: behind the setting extras.scan the scanner takes
// them in as its extras (extras.go), and without it skips them. A scan removes
// no title: one whose file is gone is marked (met.go).
//
// The scan itself runs asynchronously, one of a library at a time (scans.go):
// Trigger inserts a 'running' scanjobs row, kicks off the walk in a goroutine,
// and returns the job id immediately. The goroutine stamps the job 'done' or
// 'failed'.
//
// The goroutine is this process's: a process that stops while it scans fails
// the job as it does (Stop), and one that crashes never stamps it. So a job
// names the process that runs it (Runner), and the
// walk gives it a word every so often (its heartbeat). At startup the service
// fails, interrupted, the jobs a previous process of its host left running
// (FailInterrupted), and the reaper (retry.Service.ReapScans) fails a job
// silent for longer than the scan's timeout, timed out.
package scanner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/folderwatch"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// deletedByScanner is how the deletion log names the scanner when it removes an
// item on its own.
const deletedByScanner = "katalog-manager/scanner"

// createdByScanner is who the catalog says made an item the scanner made: the
// name an item's record gives its creator (library.creatorOf), so the row and
// the record agree.
const createdByScanner = deletedByScanner

// InterruptedReason is what a scan job a previous process left running says
// once it is failed at startup.
const InterruptedReason = "interrupted: the service restarted while the scan ran"

// runner is this process, as the scan jobs it runs name it (Runner).
var runner = func() string {
	host, _ := os.Hostname()
	host = strings.ReplaceAll(strings.TrimSpace(host), "/", "-")
	if host == "" {
		host = "unknown"
	}
	tag := make([]byte, 4)
	_, _ = rand.Read(tag)
	return host + "/" + hex.EncodeToString(tag)
}()

// Runner is this process, as a scan job it runs names it: "<host>/<boot>", the
// host it runs on (a pod's name) and a tag it drew when it started. A job of
// this host with another tag is a previous process's.
func Runner() string { return runner }

// Scanner is the NFS filesystem walker / upserter.
type Scanner struct {
	st    *store.Store
	cfg   config.Config
	steps *processing.Steps
	prod  *events.Producer // nil-safe: emits stube.catalog.item.discovered on new items
	// runner is the process the scan jobs it starts name (Runner).
	runner string
	// beat is how often at most a walk gives its job a word (beatInterval).
	beat time.Duration
	// extras sends the triggers of the extras the scanner takes in; nil:
	// they wait for the sweep.
	extras ExtraSender
	// enrichment is asked again for a title whose details file no longer gives
	// a field (details.go); nil: its next refresh gives the field its value.
	enrichment Refresher
	// life ends with stop, and running are the scans at work (Stop).
	life    context.Context
	stop    context.CancelFunc
	running sync.WaitGroup
	// listEvery is how often a scan writes the files it lists, and settleMost
	// how long it waits at most for the new files that are still changing.
	listEvery, settleMost time.Duration
	// looking is what a test does as a scan looks for the files that are gone.
	looking func()
	// scheduleEvery is how often it is asked which scan is due (schedule.go), and
	// woken asks at once. zone is the server's own time zone, in which a night's
	// hour is read, and clock the time it is when the database says now (tests).
	scheduleEvery time.Duration
	woken         chan struct{}
	zone          *time.Location
	clock         func(now time.Time) time.Time
	// saidSettle is the last value of scan.settle that the log said is none.
	saidSettle atomic.Value
	// asked are the libraries, by id, a full scan of which waits for the one of
	// reported paths that runs (ask).
	asked sync.Map
	// openWatch watches folders, and watchAgain is how long those that can't be
	// watched rest (watch.go).
	openWatch  func(ctx context.Context, dirs, skip []string, takes func(string) bool) (*folderwatch.Watch, error)
	watchAgain time.Duration
}

// settleMost is how long a scan waits at most for new files to settle.
const settleMost = 2 * time.Minute

// New constructs a Scanner. Matches graph.ScanRunner structurally via Trigger.
// prod may be nil (events disabled) — the producer is nil-safe.
func New(st *store.Store, cfg config.Config, steps *processing.Steps, prod *events.Producer) *Scanner {
	s := &Scanner{st: st, cfg: cfg, steps: steps, prod: prod, runner: Runner(),
		beat: beatInterval(cfg.RetryPolicy().Timeout("scan")), listEvery: listEvery, settleMost: settleMost,
		scheduleEvery: scheduleEvery, woken: make(chan struct{}, 1), zone: time.Local,
		clock: func(now time.Time) time.Time { return now }, openWatch: folderwatch.Open, watchAgain: watchAgain}
	s.life, s.stop = context.WithCancel(context.Background())
	return s
}

// beatInterval is how often at most a walk gives its job a word: every 30
// seconds, or every third of the scan's timeout when that is shorter, so a
// scan that walks is never silent for as long as its timeout.
func beatInterval(timeout time.Duration) time.Duration {
	return min(30*time.Second, timeout/3)
}

// FailInterrupted fails the scan jobs a previous process left running
// (store.FailInterruptedScanJobs), saying InterruptedReason, and returns how
// many: a scan runs in the process that started it, so one a restart cut short
// never ends. main calls it at startup, before this process starts a scan.
func (s *Scanner) FailInterrupted(ctx context.Context) (int, error) {
	return s.st.FailInterruptedScanJobs(ctx, s.runner, InterruptedReason)
}

// scanResult accumulates the walk counters (mirrors NfsScanner.Result), and
// its report: what it passed over and left alone, the first maxReport of it.
// rec lists the scan's files, by the folders of the walk xs; nil: nowhere.
type scanResult struct {
	rec *recorder
	xs  *walkState
	// away are the folders of the libraries it passed over, by name.
	away map[string]bool

	filesSeen     int32
	itemsInserted int32
	itemsUpdated  int32
	// failed are the files the catalog did not take in for an error.
	failed     int
	report     []model.ScanNote
	unreported int
	// again are the files a scan of reported paths could not take in or read.
	again []string
}

// tryAgain keeps the file at path for the next scan of reported paths, when this
// is one: a full scan is followed by one that reads every file.
func (r *scanResult) tryAgain(path string) {
	if r.xs != nil && r.xs.scan != nil && r.xs.scan.paths != nil {
		r.again = append(r.again, path)
	}
}

// fail counts the file at path, which err kept out of the catalog, and says it
// in the log.
func (r *scanResult) fail(path string, err error) {
	r.failed++
	r.tryAgain(path)
	logf("scanner: %s could not be taken in, the next scan tries it again: %v", path, err)
}

// maxReport is the most a scan's report holds; the log says every one.
const maxReport = 1000

// note adds n to the report, and says it in the log.
func (r *scanResult) note(n model.ScanNote) {
	item := ""
	if n.ItemID != nil {
		item = " (item " + *n.ItemID + ")"
	}
	logf("scanner: %s %s%s: %s", n.Kind, n.Path, item, n.Reason)
	if len(r.report) >= maxReport {
		r.unreported++
		return
	}
	r.report = append(r.report, n)
}

// saw keeps, for a page that shows the scan, how many files it met so far.
func (r *scanResult) saw() {
	if r.rec != nil {
		r.rec.saw(r.filesSeen)
	}
}

// runScan executes the walk and finalises the scan job, on a catalog without
// migration 066 (runLibrary with it). It never panics out: a missing root
// finishes the job cleanly (status done, zero counters — matching the Java
// "warn + empty result, no error"); a walk error finishes it failed, its
// counters left at their INSERT-time zeros.
// It scans the folders of the library of, "" for every folder.
func (s *Scanner) runScan(ctx context.Context, jobID, of string) {
	res, err := s.walkOf(ctx, s.heartbeat(ctx, jobID), of)
	if s.life.Err() != nil {
		err = errStopped
	}
	r := resultOf(jobID, res, err)
	if err != nil {
		r = store.ScanJobResult{Status: "failed", ErrorMessage: r.ErrorMessage}
	}
	_ = s.st.FinishScanJob(context.WithoutCancel(ctx), jobID, r)
}

// heartbeat is what a walk calls at every entry it visits: at most every
// s.beat it gives the job a word (store.BeatScanJob). A scan that walks is so
// never taken for lost, and one stuck on a single entry (a mount that hangs)
// falls silent, for the reaper. A word that cannot be written is let go; the
// next one may be.
func (s *Scanner) heartbeat(ctx context.Context, jobID string) func() {
	last := time.Now()
	return func() {
		if time.Since(last) < s.beat {
			return
		}
		last = time.Now()
		_ = s.st.BeatScanJob(ctx, jobID)
	}
}

// walk is walkOf every folder.
func (s *Scanner) walk(ctx context.Context, beat func()) (scanResult, error) {
	return s.walkOf(ctx, beat, "")
}

// walkOf performs the filesystem traversal, calling beat at every entry it
// visits. If the root does not exist it returns an empty result and nil error
// (graceful no-op, like NfsScanner.scan).
//
// A folder whose name begins with a dot is passed over as a dot file is, in an
// added folder of a library (a volume's trash, say) and, with the setting
// library.layout=v2, everywhere; then the root is ARRIVALS_ROOT, and every file
// is told by its size and quick hash among the originals the library knows
// (library.go).
//
// After the root come the folders of the libraries that lie outside it
// (walkFolder).
//
// Of one library (only its id) it walks the folders alone, and the root if it is
// a first library: there it takes the files of the library's kind, and walks no
// other library's folder. One that is gone by then has none.
func (s *Scanner) walkOf(ctx context.Context, beat func(), only string) (scanResult, error) {
	return s.walkScan(ctx, &scan{library: only, beat: beat})
}

// walkScan is walkOf for the scan sc, which lists its files. The files that are
// new and still being written it looks at once more at the end (secondLook), and
// after a full walk of a library it marks the titles whose file it did not meet
// (markGone). The scan that makes the first libraries walks the default folder
// alone.
func (s *Scanner) walkScan(ctx context.Context, sc *scan) (scanResult, error) {
	res := scanResult{rec: sc.rec}
	beat, only := sc.beat, sc.library
	var of *store.Library
	if only != "" {
		all, err := s.st.Libraries(ctx, only)
		if err != nil {
			return res, fmt.Errorf("the library %s could not be read: %w", only, err)
		}
		if len(all) == 0 {
			return res, nil
		}
		of = all[0]
		sc.first = of.First
	}
	links := s.linkRecorder()
	root := s.cfg.NFSRoot
	var lib *library.Paths
	if set, err := library.ReadSettings(ctx, s.st.Pool()); err != nil {
		return res, fmt.Errorf("the library's settings could not be read: %w", err)
	} else if set.V2() {
		p := library.PathsOf(s.cfg)
		lib, root = &p, p.Arrivals
	}

	abs, err := filepath.Abs(root)
	if err != nil {
		return res, err
	}
	if sc.paths != nil {
		root = abs // the reported paths are absolute
	}
	rows, err := store.AddedFolders(ctx, s.st.Pool())
	if err != nil {
		return res, fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	sc.added, sc.read = rows, true
	folders, ignored, err := s.addedFolders(ctx, abs, lib != nil)
	if err != nil {
		return res, fmt.Errorf("the libraries' folders could not be read: %w", err)
	}
	var volumes []string // the paths of every library's folders on volumes that are not mounted
	for _, f := range ignored {
		if f.unmounted {
			volumes = append(volumes, f.path)
		}
	}
	if of != nil {
		ignored = slices.DeleteFunc(ignored, func(f ignoredFolder) bool { return f.library != of.ID })
	}
	if len(ignored) > 0 {
		said := make([]string, len(ignored))
		for i, f := range ignored {
			said[i] = f.name + " (" + f.library + "): " + f.why
			if of != nil && f.unmounted {
				res.passesFolder(ctx, f.name)
			}
		}
		logf("scanner: %d folders of libraries are not read as theirs: %s", len(ignored), strings.Join(said, "; "))
	}
	// Root missing/unreadable: warn-equivalent no-op, no error; the added
	// folders the walk of the root does not meet are walked all the same.
	info, statErr := storage.Stat(root)
	rootThere := statErr == nil && info.IsDir()
	apart := func(f libraryFolder) bool { return f.outside }
	if of == nil || of.First {
		defer s.reach(ctx, abs, only, &res)
	} else {
		defer s.reach(ctx, "", only, &res)
		rootThere = false
	}
	if of != nil {
		apart = func(f libraryFolder) bool { return f.library == of.ID && (f.outside || !of.First) }
	}
	if sc.firsts {
		apart = func(libraryFolder) bool { return false }
	}
	var more []string // the arrivals of the further storages
	if of == nil || of.First {
		more = s.moreArrivals(lib != nil)
	}
	if !rootThere && len(more) == 0 && !slices.ContainsFunc(folders, apart) {
		if of == nil || of.First {
			res.passesFolder(ctx, abs)
		}
		return res, nil
	}

	covers, err := library.CoversReady(ctx, s.st.Pool())
	if err != nil {
		return res, fmt.Errorf("whether the catalog links the episodes a file covers could not be read: %w", err)
	}
	xs := newWalkState(s.extrasOn(ctx))
	xs.covers, xs.v2, xs.root, xs.folders, xs.added, xs.of = covers, lib != nil, abs, folders, rows, of
	xs.more = s.moreArrivals(lib != nil)
	xs.scan, xs.settle, xs.volumes = sc, s.settleOf(ctx, s.st.Pool()), volumes
	for _, f := range ignored {
		if of != nil && f.unmounted {
			xs.unmounted = append(xs.unmounted, f.path)
		}
	}
	res.xs = xs
	if xs.marks, err = s.st.LibraryScansReady(ctx); err != nil {
		return res, fmt.Errorf("whether the catalog keeps the files of a scan could not be read: %w", err)
	}
	xs.details = s.detailsOf(ctx, sc)
	// What the files no longer give is enrichment's again, also of a walk
	// that does not get to its end.
	defer s.askEnrichment(xs)
	if of != nil && of.First && of.Kind != store.LibraryOfMovies {
		// The files of no library, songs, go with the first movies library's scan.
		all, err := s.st.Libraries(ctx, "")
		if err != nil {
			return res, fmt.Errorf("the libraries could not be read: %w", err)
		}
		xs.others = !slices.ContainsFunc(all, func(l *store.Library) bool { return l.First && l.Kind == store.LibraryOfMovies })
	} else {
		xs.others = true
	}
	if xs.v2 {
		if xs.folderIDs, err = store.SourceFoldersReady(ctx, s.st.Pool()); err != nil {
			return res, fmt.Errorf("whether the catalog keeps the originals' folders could not be read: %w", err)
		}
	}
	// root is the folder that is walked: the default folder, also for a folder
	// outside it, or the arrivals of a further storage.
	visit := func(root, path string, d fs.DirEntry, err error) error {
		beat()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// Per-entry errors (e.g. unreadable dir) are skipped, not fatal —
			// mirrors the per-file try/catch in NfsScanner.visitFile. Nothing in
			// such a folder is taken for gone.
			if d != nil && d.IsDir() {
				if !library.NotThere(err) {
					logf("scanner: the folder %s can't be read, and is passed over: %v", path, err)
					xs.unread = append(xs.unread, absOf(path))
					res.passes(ctx, absOf(path), model.ScanFolderUnavailable, nil)
				}
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				_, _, added := xs.folderOf(absOf(path))
				if lib != nil || added || library.IsBeside(d.Name()) {
					return fs.SkipDir
				}
			}
			if (of != nil || sc.firsts) && slices.ContainsFunc(folders, func(f libraryFolder) bool {
				return f.dir == path && (of == nil || f.library != of.ID)
			}) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasPrefix(d.Name(), ".") {
			xs.files++
		}
		xs.meets(absOf(path))
		if lib != nil && d.Type()&fs.ModeSymlink != 0 && !strings.HasPrefix(d.Name(), ".") && lib.LinksElsewhere(absOf(path)) {
			res.passes(ctx, absOf(path), model.ScanOtherStorage, nil)
			return nil
		}
		// Per-file processing is best-effort; a failure on one file must not
		// abort the whole walk.
		s.processFile(ctx, root, path, d, &res, xs, lib)
		res.saw()
		links.see(ctx, path, d)
		return nil
	}
	from := func(root string) fs.WalkDirFunc {
		return func(path string, d fs.DirEntry, err error) error { return visit(root, path, d, err) }
	}
	rootWent := false
	went := map[string]bool{}
	if sc.paths != nil {
		if of == nil || of.First {
			if rootWent, err = s.walkPaths(ctx, abs, abs, xs, &res, from(root)); err != nil {
				return res, err
			}
		}
	} else if rootThere {
		if rootWent, err = s.walkRoot(ctx, root, abs, xs, &res, from(root)); err != nil {
			return res, err
		}
	} else if of == nil || of.First {
		res.passesFolder(ctx, abs)
	}
	// The arrivals of the further storages are a part of the default folder. Of
	// one that is away nothing is read, and nothing in it is gone.
	for _, dir := range more {
		if sc.paths != nil {
			went[dir], err = s.walkPaths(ctx, dir, dir, xs, &res, from(dir))
		} else {
			went[dir], err = s.walkRoot(ctx, dir, dir, xs, &res, from(dir))
		}
		if err != nil {
			return res, err
		}
	}
	for _, f := range folders {
		switch {
		case !apart(f):
		case sc.paths != nil:
			if went[f.dir], err = s.walkPaths(ctx, f.dir, f.name, xs, &res, from(root)); err != nil {
				return res, err
			}
		default:
			if went[f.dir], err = s.walkFolder(ctx, f, xs, &res, from(root)); err != nil {
				return res, err
			}
		}
	}
	if err := s.secondLook(ctx, xs, &res, lib, beat); err != nil {
		return res, err
	}
	// The extras once every title's file is in: a trailer is walked before
	// the film it names ("Sintel-trailer.mkv" before "Sintel.mkv"). So are
	// the episodes a file covers besides its first: an episode's own file may
	// be walked after the file that covers it ("S05E19-20.mkv" before
	// "S05E20.mkv"), and wins.
	if xs.on {
		s.takeFound(ctx, xs, &res, root, rootWent, went)
	}
	s.linkCovered(ctx, xs, &res)
	s.writeFirst(ctx, xs)
	job := ""
	if sc.rec != nil {
		job = sc.rec.job
	}
	if err := s.markGone(ctx, xs, &res, job, beat); err != nil {
		return res, err
	}
	return res, ctx.Err()
}

// errSeriesGone says that the series a new episode was to go into was removed
// since the scan found it.
var errSeriesGone = errors.New("its series was removed meanwhile")

// newItem records a new title of the file at path, its item and its primary
// asset, in one transaction under the lock the ingest and replaceSource take
// on the path, which it reads again first: a replace that takes this file
// into the arrivals and gives a title it in its transaction, or an ingest of
// it, holding the lock now, is waited for, and the path is that title's file
// then. The file is read again too, under the lock, as the scan reads it (a
// link to a file is that file): one gone meanwhile (a replace that failed
// handed it back), or a folder now, and with the library's v2 layout (v2) one
// the library has as an original now or of another size than the scan met
// (size), is no title the scan made: the next scan sees what is there.
// It answers the item made, "" when the path is a title's file or no file
// the scan met. libraryID is the library of the added folder that holds the
// file; "": the catalog places the title, in its series' library or in the
// first of its kind. With marks (migration 066) the file's own time is kept,
// as the size is: a file that changes before the next scan is seen by it.
func (s *Scanner) newItem(ctx context.Context, path, typ, title string, year *int32, parentID *string,
	seasonNumber, episodeNumber *int32, size int64, v2 bool, libraryID string, marks bool) (string, error) {
	tx, err := s.st.Pool().Begin(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, path); err != nil {
		return "", err
	}
	var taken string
	switch err := tx.QueryRow(ctx, `SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1 LIMIT 1`, path).
		Scan(&taken); {
	case err == nil:
		return "", nil
	case !errors.Is(err, pgx.ErrNoRows):
		return "", err
	}
	fi, err := storage.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		logf("scanner: %s is gone once the scan had its lock: no title is made of it", path)
		return "", nil
	case err != nil:
		return "", err
	case fi.IsDir():
		logf("scanner: %s is a folder once the scan had its lock: no title is made of it", path)
		return "", nil
	case v2 && fi.Size() != size:
		logf("scanner: %s is of %d bytes once the scan had its lock, %d when it met it: no title is made of it now, "+
			"the next scan sees it as it is", path, fi.Size(), size)
		return "", nil
	}
	if v2 {
		switch k, err := library.SourceAt(ctx, tx, path); {
		case err != nil:
			return "", err
		case k != nil && (k.State == library.SourcePresent || k.State == library.SourceRetiring || k.State == library.SourceSuperseded):
			logf("scanner: %s is an original of item %s (%s) once the scan had its lock: no title is made of it", path,
				k.ItemID, k.State)
			return "", nil
		}
	}
	// The series is held until the episode is in it: one a hand-over emptied
	// and removed since the scan found it takes no episode.
	if parentID != nil {
		var one int
		if err := tx.QueryRow(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 FOR NO KEY UPDATE`, *parentID).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return "", errSeriesGone
		} else if err != nil {
			return "", err
		}
	}
	var itemID string
	cols, values := "id, type, title, sorttitle, year, parent_id, seasonnumber, episodenumber, createdby, createdat, modifiedat",
		"gen_random_uuid()::varchar, $1, $2, $3, $4, $5, $6, $7, '"+createdByScanner+"', now(), now()"
	args := []any{typ, title, strings.ToLower(title), year, parentID, seasonNumber, episodeNumber}
	if libraryID != "" {
		cols, values = cols+", library_id", values+", $8"
		args = append(args, libraryID)
	}
	if err := tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_items (`+cols+`) VALUES (`+values+`) RETURNING id`, args...).
		Scan(&itemID); err != nil {
		return "", err
	}
	if err := store.NamedBy(ctx, tx, store.ByFile, itemID); err != nil {
		return "", err
	}
	if err := library.PathsOf(s.cfg).KeptWith(ctx, tx, path, itemID); err != nil {
		return "", err
	}
	cols, values, args = "id, item_id, path, sizebytes, isprimary", "gen_random_uuid()::varchar, $1, $2, $3, true", []any{itemID, path, size}
	if marks {
		cols, values = cols+", filemodifiedat", values+", $4"
		args = append(args, fi.ModTime().Truncate(time.Microsecond))
	}
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets (`+cols+`) VALUES (`+values+`)`, args...); err != nil {
		return "", err
	}
	// With its row written no replace deletes the file as an old one (it
	// waits for the row); one that did before is seen here.
	if _, err := storage.Stat(path); err != nil {
		logf("scanner: %s went meanwhile, no title is made of it: %v", path, err)
		return "", nil
	}
	return itemID, tx.Commit(ctx)
}

// absOf is path made absolute, path itself where it cannot be.
func absOf(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// processFile classifies one regular file and upserts the catalog rows for it.
// Errors are swallowed (logged-equivalent) so the walk continues. lib is the
// library's paths with library.layout=v2, nil otherwise.
func (s *Scanner) processFile(ctx context.Context, root, path string, d fs.DirEntry, res *scanResult, xs *walkState,
	lib *library.Paths) {
	name := d.Name()
	// Skip hidden / transcoder-scratch dotfiles + extensionless files.
	if strings.HasPrefix(name, ".") {
		return
	}
	dot := strings.LastIndex(name, ".")
	if dot < 0 {
		return
	}
	ext := strings.ToLower(name[dot:])
	isVideo := videoExts[ext]
	isAudio := audioExts[ext]
	absPath := absOf(path)
	if processing.IsDiscImage(name) {
		if s.itsOwn(xs, root, path, absPath) {
			s.passOverDiscImage(ctx, path, res)
		}
		return
	}
	if !isVideo && !isAudio {
		return
	}

	if !xs.looked {
		res.filesSeen++
	}

	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	rel = filepath.ToSlash(rel)

	pool := s.st.Pool()
	known, err := s.fileAt(ctx, xs, absPath)
	if err != nil {
		res.fail(absPath, err)
		return
	}

	// A title's extra is no item of its own (extras.go). One that is a title's
	// file stays it.
	if isVideo && (known == nil || known.kind == "trailer") {
		if x, ok := xs.extraFileOf(absPath, name); ok {
			if known != nil {
				s.dropTrailerRow(ctx, absPath)
			}
			if xs.on && s.settledExtra(ctx, xs, res, root, absPath) {
				xs.found = append(xs.found, x)
			}
			return
		}
	}

	// What the file is: in an added folder of a library what that library's
	// kind says, and in the default folder what its name and path say.
	folder, inFolder, added := xs.folderOf(absPath)
	var typ, libraryID, show string
	if added {
		typ = folder.fileType(isAudio)
		if store.LibraryKind(typ) != "" {
			libraryID = folder.library
		}
		show = showInFolder(inFolder, name)
	} else {
		typ = classify(rel, isVideo, isAudio)
		kind := store.LibraryKind(typ)
		if kind == "" && !xs.others || kind != "" && (xs.scan.firsts || xs.of != nil && kind != xs.of.Kind) {
			// The other first library's, whose own scan takes it in: it is made
			// when there is none.
			s.firstLibrary(ctx, xs, typ)
			res.filesSeen--
			return
		}
		s.firstLibrary(ctx, xs, typ)
		show = showName(rel, name)
	}
	title := extractTitle(name, typ)
	year := extractYear(name)
	var seasonNumber, episodeNumber *int32
	var parentID *string
	var newSeriesID string // set when this file created a series parent (emit one discovered)
	// The episodes the file covers: its first, which it belongs to, and the
	// others of a range its name numbers (covers.go).
	numbers, numbered := firstEpisodeToken(name)

	var itemID string
	if known == nil {
		// A file that is still being written is no title yet (secondLook).
		info, ok := s.readable(ctx, absPath, res, nil)
		if !ok || !s.settled(ctx, xs, res, root, absPath, info) {
			return
		}
		size := info.Size()
		if away, err := s.movedAway(ctx, xs, absPath); err != nil {
			res.fail(absPath, err)
			return
		} else if away {
			return
		}
		// A file the library knows by its size and quick hash is no new title.
		var fixity *fixity
		if lib != nil {
			f, known := s.knownArrival(ctx, *lib, absPath, res)
			if known || f == nil {
				return
			}
			fixity = f
		}
		// The size the file has when its quick hash was taken, which its
		// source records too: the directory entry's may be from before the
		// file was all there, or none (0) when it could not be read.
		if fixity != nil {
			size = fixity.size
		}
		// A new episode: its series, found by its name within the library it
		// goes into, or made. A file the catalog knows gets none: a scan
		// moves no title, and makes no series for a file that has its own.
		if typ == "episode" {
			if added && !numbered {
				res.note(model.ScanNote{Kind: model.ScanNoteNoEpisodeNumber, Path: absPath, Reason: noEpisodeNumber})
				res.passes(ctx, absPath, model.ScanNoteNoEpisodeNumber, nil)
				return
			}
			seasonNumber, episodeNumber = episodeCoords(name)
			if sid, created := s.resolveSeriesParent(ctx, pool, xs, show, libraryID, absPath); sid != "" {
				parentID = &sid
				if created {
					newSeriesID = sid
				}
			}
		}
		// New item: INSERT items + primary asset (newItem) + seed the 'scan'
		// step. A file an ingest or a replace made a title's file meanwhile
		// is no new title: the next scan finds it that title's.
		id, err := s.newItem(ctx, absPath, typ, title, year, parentID, seasonNumber, episodeNumber, size, lib != nil,
			libraryID, xs.marks)
		if errors.Is(err, errSeriesGone) {
			// Its series is looked for again, or made again, once.
			parentID, newSeriesID = nil, ""
			if sid, created := s.resolveSeriesParent(ctx, pool, xs, show, libraryID, absPath); sid != "" {
				parentID = &sid
				if created {
					newSeriesID = sid
				}
			}
			id, err = s.newItem(ctx, absPath, typ, title, year, parentID, seasonNumber, episodeNumber, size, lib != nil,
				libraryID, xs.marks)
		}
		if err != nil {
			res.fail(absPath, err)
			return
		}
		if id == "" {
			return
		}
		itemID = id
		res.itemsInserted++
		res.lists(ctx, absPath, model.ScanAdded, model.ScanAdded, &id, nil)
		if fixity != nil {
			s.addSource(ctx, *lib, itemID, absPath, *fixity)
		}

		// Seed processing steps for the freshly-ingested item (the scan step is
		// done the moment the scanner records the file). Best-effort: a step
		// failure must not abort ingestion.
		_ = s.steps.Upsert(ctx, itemID, "scan", processing.StatusDone, nil, nil)

		// What the details files beside it say, before enrichment is asked.
		if isVideo {
			s.readDetails(ctx, xs, res, itemID, typ, absPath)
			if typ == "episode" && parentID != nil {
				s.showDetails(ctx, xs, res, *parentID, itemID, absPath)
			}
		}

		// Event-driven trigger: a brand-new item enters the pipeline. Emit
		// discovered -> the enricher consumes it (replaces the old poll ticker).
		// Only on INSERT — a re-scan of an existing file must not re-fire.
		s.discovered(ctx, itemID, typ)

		// A brand-new series parent (created by this episode) also enters the
		// pipeline: its discovered event drives enrichSeries (TMDB TV match +
		// child-episode backfill). Emitted once, only when newly created.
		if newSeriesID != "" {
			s.discovered(ctx, newSeriesID, "series")
		}
	} else {
		// Existing item: its asset's size and time when they changed, and
		// nothing of the item (never clobber TMDB-owned fields; with the v2
		// layout modifiedat says what the library's projection shows changed).
		// The size of an original not recorded yet comes with its quick hash.
		itemID = known.item
		res.itemsUpdated++
		info, err := storage.Stat(absPath)
		if err != nil {
			// A link that leads nowhere is there, and says nothing of its file.
			if _, gone := storage.Lstat(absPath); gone == nil {
				logf("scanner: %s, the file of item %s, can't be read: %v", absPath, itemID, err)
				res.passes(ctx, absPath, model.ScanUnreadable, &itemID)
			}
			return
		}
		if !info.Mode().IsRegular() {
			return // a pipe, say, which no reader comes back from
		}
		if lib != nil {
			s.refix(ctx, *lib, itemID, absPath, info.Size())
		}
		s.meetKnown(ctx, xs, res, known, absPath, d, info)
		// Its title's details files, by the type the title has.
		if isVideo && known.primary {
			s.readDetails(ctx, xs, res, itemID, known.typ, absPath)
			if known.typ == "episode" {
				s.showDetails(ctx, xs, res, "", itemID, absPath)
			}
		}
	}

	if typ == "episode" && isVideo {
		s.coverEpisodes(ctx, xs, itemID, absPath, numbers, numbered, title, year)
	}
	if isVideo {
		s.sidecarSubtitles(ctx, pool, path, itemID, xs.list(filepath.Dir(path)))
	}
}

// firstLibrary has the catalog make the first library of the kind a file of
// the type typ belongs to when the walk meets the first such file and no
// library of the kind has the default folder, the scan root
// (store.FirstLibrary): also of a file that makes no title, as one the
// catalog knows. A title made is put into it by the catalog itself. It is
// best-effort, asked once of a kind in a walk: without migration 061 the
// titles are taken in as before.
func (s *Scanner) firstLibrary(ctx context.Context, xs *walkState, typ string) {
	kind := store.LibraryKind(typ)
	if kind == "" || xs.libraries[kind] {
		return
	}
	xs.libraries[kind] = true
	there, err := s.st.HasFirstLibrary(ctx, kind)
	id := ""
	if err == nil {
		id, err = s.st.FirstLibrary(ctx, kind)
	}
	if err != nil {
		logf("scanner: the first library of %s could not be found or made: %v", kind, err)
		return
	}
	// A scan of a library takes in its own files alone: the library it made on
	// the way gets a scan of its own.
	if there || xs.scan.rec == nil {
		return
	}
	logf("scanner: the first library of %s is made: %s", kind, id)
	if _, err := s.start(ctx, id, xs.scan.by); err != nil {
		logf("scanner: no scan of the library %s could be started: %v", id, err)
	}
}

// itsOwn reports whether the video at path is one for the walk to say something
// of: in the default folder a scan of a first library leaves the others' files,
// as the one that makes the first libraries leaves every one.
func (s *Scanner) itsOwn(xs *walkState, root, path, absPath string) bool {
	if _, _, added := xs.folderOf(absPath); added {
		return true
	}
	if xs.scan.firsts {
		return false
	}
	rel, err := filepath.Rel(root, path)
	if err != nil {
		rel = path
	}
	return xs.of == nil || store.LibraryKind(classify(filepath.ToSlash(rel), true, false)) == xs.of.Kind
}

// discovered sends the discovered event of the item id, of the type typ, the
// scan made: it enters the pipeline, and the event names its identities (an
// episode's numbers and its series' reference ids, as the catalog holds them).
func (s *Scanner) discovered(ctx context.Context, id, typ string) {
	ev := events.NewItemEvent(id)
	ev.Type = typ
	ev.Step = "tmdb"
	ev.Source = "scan"
	if s.prod.Enabled() {
		ev.Identity = s.st.EventIdentity(ctx, id)
	}
	s.prod.EmitItem(ctx, events.TopicDiscovered, ev)
}

// resolveSeriesParent finds (or creates) the series parent item for an episode
// file, returning its id and whether it was newly created (so the caller emits a
// single discovered event for a new series). show is what names the show, as the
// file's folder or name spells it, and libraryID the library of the added folder
// that holds the file ("": the default folder, whose episodes are the first
// shows library's). A series is found by its name within that library: on the
// normalised show title (sorttitle); one of the default folder also where an
// admin moved it (defaultSeries). The series row is metadata-only — it has NO playback asset,
// so it never enters analyze/transcode/package (gated in the enrich consumer);
// TMDB fills its title/year/artwork via enrichSeries. Best-effort: any DB error
// yields ("", false) and the episode is ingested without a parent. A series made
// is kept on the storage of path, the episode's file.
//
// Two scans at once, as one a folder that was added started beside one that ran,
// make a series once: it is made under a lock on its name in the library, and
// looked for again first.
func (s *Scanner) resolveSeriesParent(ctx context.Context, pool *pgxpool.Pool, xs *walkState, show, libraryID, path string) (string, bool) {
	title := showTitle(show)
	if strings.TrimSpace(title) == "" {
		return "", false
	}
	sort := strings.ToLower(title)

	// The library the name is looked up in. On a catalog without libraries
	// (migration 061 not applied) there is none, and the whole catalog is.
	within := libraryID
	if within == "" {
		if id, err := s.st.FirstLibrary(ctx, store.LibraryOfShows); err == nil {
			within = id
		}
	}

	// A series is found by the name the scanner made it under (scantitle,
	// migration 046) before its sort title: enrichment gives a series the
	// reference database's title, and a file of the same folder scanned
	// after that would otherwise make the show another series. With the
	// files beside titles (071) a sort title a details file gave counts for
	// nothing (store.SeriesNameSQL). The series made under the name comes
	// first; without 046, the sort title alone.
	byScanTitle, _ := s.st.SeriesScanTitleReady(ctx)
	besides, err := s.st.SidecarFilesReady(ctx, pool)
	if err != nil {
		logf("scanner: whether the catalog has the series %q could not be read: %v", title, err)
		return "", false
	}
	find := func(q store.Querier) (id string, err error) {
		if libraryID == "" && within != "" {
			return s.defaultSeries(ctx, q, xs, sort, showYear(show), within, byScanTitle, besides)
		}
		in, args := "", []any{sort}
		if within != "" {
			in, args = " AND (i.library_id = $2 OR i.library_id IS NULL)", append(args, within)
		}
		find := `SELECT i.id FROM com_nalet_katalog_items i WHERE i.type = 'series' AND i.sorttitle = $1` + in + ` LIMIT 1`
		if byScanTitle {
			join, named := "", "i.sorttitle = $1"
			if besides {
				join, named, _ = store.SeriesNameSQL()
			}
			find = `SELECT i.id FROM com_nalet_katalog_items i ` + join + ` WHERE i.type = 'series'
				AND (i.scantitle = $1 OR ` + named + `)` + in + `
				ORDER BY (i.scantitle = $1) DESC NULLS LAST, i.createdat, i.id LIMIT 1`
		}
		if err := q.QueryRow(ctx, find, args...).Scan(&id); !errors.Is(err, pgx.ErrNoRows) {
			return id, err
		}
		return "", nil
	}
	switch id, err := find(pool); {
	case err != nil:
		logf("scanner: whether the catalog has the series %q could not be read: %v", title, err)
		return "", false
	case id != "":
		return id, false
	}

	// The year its folder names goes with the series, so enrichment asks the
	// reference database for the show of that year, not a namesake. The
	// series is made as POST /api/ingest makes one it is handed by its
	// identity (store.MakeSeries).
	var year *int32
	if y := showYear(show); y > 0 {
		v := int32(y)
		year = &v
	}
	by := createdByScanner
	id, made, err := "", false, error(nil)
	if err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('katalog-series/' || current_schema() || '/' || $1::text || '/' || $2::text))`,
			within, sort); err != nil {
			return err
		}
		if id, err = find(tx); err != nil || id != "" {
			return err
		}
		if id, err = store.MakeSeriesIn(ctx, tx, title, year, &by, libraryID); err != nil {
			return err
		}
		made = true
		if err := library.PathsOf(s.cfg).KeptWith(ctx, tx, path, id); err != nil {
			return err
		}
		return store.NamedBy(ctx, tx, store.ByFile, id)
	}); err != nil {
		return "", false
	}
	if !made {
		return id, false
	}
	// The series parent is "scanned" the moment its first episode is seen — record
	// the step so it surfaces in the activity monitor alongside its episodes.
	_ = s.steps.Upsert(ctx, id, "scan", processing.StatusDone, nil, nil)
	return id, true
}

// scanSidecars finds subtitle files in the video's directory sharing the video
// basename (optional language suffix) and upserts subtitleassets rows. Ports
// NfsScanner.scanSidecars. Missing-table errors are swallowed.
//
// No subtitle file is the default: which one would be is the viewer's
// language to decide, not the order of the directory (Film.de.srt before
// Film.en.srt), and the packager packages each as a subtitle that is never
// the default unless forced. A row an earlier scan marked default is so no
// longer.
func (s *Scanner) scanSidecars(ctx context.Context, pool *pgxpool.Pool, videoPath, itemID string) {
	s.sidecarSubtitles(ctx, pool, videoPath, itemID, newWalkState(false).list(filepath.Dir(videoPath)))
}

// sidecarSubtitles is scanSidecars with the video's folder read already.
func (s *Scanner) sidecarSubtitles(ctx context.Context, pool *pgxpool.Pool, videoPath, itemID string, listing *dirListing) {
	videoBase := stripExt(filepath.Base(videoPath))
	dir := filepath.Dir(videoPath)
	if dir == "" {
		return
	}
	for _, name := range listing.names {
		lang, ok := sidecarName(videoBase, name)
		if !ok {
			continue
		}
		label := "Subtitles"
		if lang != "" {
			label = languageLabel(lang)
		}

		absPath, err := filepath.Abs(filepath.Join(dir, name))
		if err != nil {
			absPath = filepath.Join(dir, name)
		}
		format := strings.ToLower(filepath.Ext(name))[1:] // ext without leading dot

		var langArg, labelArg *string
		if lang != "" {
			langArg = &lang
		}
		labelArg = &label

		update := func(q store.Querier) (known bool, err error) {
			// A row that says it already is not written.
			err = q.QueryRow(ctx,
				`WITH changed AS (UPDATE com_nalet_katalog_subtitleassets SET item_id = $1, format = $2, lang = $3, label = $4, isdefault = false
				   WHERE path = $5 AND (item_id, format, lang, label, isdefault) IS DISTINCT FROM ($1, $2, $3, $4, false))
				 SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_subtitleassets WHERE path = $5)`,
				itemID, format, langArg, labelArg, absPath).Scan(&known)
			return known, err
		}
		if known, err := update(pool); known || err != nil {
			// Table missing / access error — log-equivalent debug, keep walking.
			continue
		}
		// A new row, under a lock on its path and looked for again first: of two
		// scans at once one makes it.
		_ = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('katalog-subtitle/' || current_schema() || '/' || $1::text))`,
				absPath); err != nil {
				return err
			}
			if known, err := update(tx); known || err != nil {
				return err
			}
			_, err := tx.Exec(ctx,
				`INSERT INTO com_nalet_katalog_subtitleassets
				   (id, item_id, path, format, lang, label, isdefault)
				 VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, $5, false)`,
				itemID, absPath, format, langArg, labelArg)
			return err
		})
	}
}

// sidecarName says whether name, a file's name, is a subtitle file named as
// the video whose name without its extension is videoBase: <videoBase>.<ext>
// or <videoBase>.<lang>.<ext>, ext a subtitle's (subExts), letter case aside.
// lang is the language its name gives, lowercase; "" when it gives none.
func sidecarName(videoBase, name string) (lang string, ok bool) {
	dot := strings.LastIndex(name, ".")
	if dot < 0 || !subExts[strings.ToLower(name[dot:])] {
		return "", false
	}
	base := stripExt(name)
	baseNoLang := base
	if m := langSuffix.FindStringSubmatchIndex(base); m != nil {
		// m[0]==start of the matched ".lang" suffix; compare the prefix to
		// the video basename, case-insensitively.
		prefix := base[:m[0]]
		if strings.EqualFold(prefix, videoBase) {
			baseNoLang = prefix
			lang = strings.ToLower(base[m[2]:m[3]])
		}
	}
	if !strings.EqualFold(baseNoLang, videoBase) {
		return "", false
	}
	return lang, true
}

// fileSize returns the file's byte size from the DirEntry, falling back to 0 if
// the underlying FileInfo is unavailable.
func fileSize(d fs.DirEntry) int64 {
	info, err := d.Info()
	if err != nil {
		return 0
	}
	return info.Size()
}
