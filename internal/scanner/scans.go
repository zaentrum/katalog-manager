package scanner

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A scan is of one library (change L.C6 of the specification). One of a library
// runs at a time, over every instance of the service: the job's row says so
// (store.StartLibraryScan), and the scan of one library never waits for
// another's. It lists each file it adds, finds changed, finds gone or passes
// over, while it runs (recorder). A scan whose job runs no more, as the reaper
// took it for lost, stops at its next word (errLost), so that it is not at work
// beside the one that follows it.

// scan is one scan at work: its library ("" for every folder), what started it,
// what it calls at each entry it meets, and where it lists its files, nil for
// nowhere.
type scan struct {
	library string
	by      model.ScanBy
	beat    func()
	rec     *recorder
	// firsts: it makes the first libraries, and takes in only what belongs to none.
	firsts bool
	// added are the added folders as it began, and first says that its library
	// had the default folder; both are known once it has read them.
	added []store.AddedFolder
	first bool
	read  bool
	// paths are those the scan looks at alone, as they were reported, nil for
	// every folder of its library; failed is called when it did not end well, and
	// else again with the files it could not take in or read, if there are any.
	paths  []string
	failed func()
	again  func(paths []string)
}

// errLost ends a scan whose job runs no more, and errStopped those that run as
// the service stops.
var (
	errLost    = errors.New("the scan's job runs no more")
	errStopped = errors.New(InterruptedReason)
)

// Trigger starts a scan of every library and answers the job of the first by
// the libraries' names. While no library has the default folder it starts the
// scan that makes the first libraries too, and answers it when there is no
// library. Only source 'nfs' is accepted (mirrors ScanController POST /api/scan
// returning 400 for anything else). On a catalog without the libraries or
// migration 066 one scan walks every folder.
func (s *Scanner) Trigger(ctx context.Context, source string, by model.ScanBy) (string, error) {
	if source != "nfs" {
		return "", errors.New("unsupported scan source: " + source)
	}
	if ready, err := s.st.LibraryScansReady(ctx); err != nil {
		return "", err
	} else if !ready {
		return s.startUnlisted(ctx, "")
	}
	all, err := s.st.Libraries(ctx, "")
	if err != nil {
		return "", err
	}
	// The last by name first, so that the job answered is the newest too, which
	// is the one a caller finds that asks for the last scan.
	answer := ""
	var failed error
	start := func(id string) {
		if job, err := s.start(ctx, id, by); err != nil {
			logf("scanner: no scan of the library %q could be started: %v", id, err)
			failed = err
		} else {
			answer = job
		}
	}
	if !slices.ContainsFunc(all, func(l *store.Library) bool { return l.First }) {
		start("")
	}
	for _, l := range slices.Backward(all) {
		start(l.ID)
	}
	if answer == "" {
		return "", failed
	}
	return answer, nil
}

// TriggerLibrary starts a scan of the library's folders alone: the added ones
// and, of a first library, the default folder, where it takes the files of its
// kind. While one of it runs it starts none and answers that one; one of reported
// paths alone is followed by a full one (ask).
func (s *Scanner) TriggerLibrary(ctx context.Context, id string, by model.ScanBy) (string, error) {
	var all []*store.Library
	if id != "" {
		var err error
		if all, err = s.st.Libraries(ctx, id); err != nil {
			return "", err
		}
	}
	if len(all) == 0 {
		return "", &store.LibraryRefused{Code: store.RefusedNotFound, What: "unknown library: " + id}
	}
	if ready, err := s.st.LibraryScansReady(ctx); err != nil {
		return "", err
	} else if !ready {
		return s.startUnlisted(ctx, id)
	}
	return s.start(ctx, id, by)
}

// startUnlisted starts a scan as before migration 066, which lists nothing.
func (s *Scanner) startUnlisted(ctx context.Context, library string) (string, error) {
	job, err := s.st.StartScanJob(ctx, "nfs", s.runner)
	if err != nil {
		return "", err
	}
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		s.runScan(s.life, job.ID, library)
	}()
	return job.ID, nil
}

// start starts a scan of the library, "" for the one that makes the first
// libraries, unless one of it runs, and answers the job of the one that does.
// It is detached from ctx, which ends with the request that asked for it.
func (s *Scanner) start(ctx context.Context, library string, by model.ScanBy) (string, error) {
	if s.life.Err() != nil {
		return "", errStopped
	}
	job, started, err := s.st.StartLibraryScan(ctx, library, by, s.runner)
	if err != nil {
		return "", err
	}
	if started {
		s.run(job.ID, &scan{library: library, by: by})
	} else if job.Scope != nil && *job.Scope == store.ScanOfChanges {
		s.ask(library, job.ID, by)
	}
	return job.ID, nil
}

// ask has a full scan of the library started once the one that runs has ended,
// job, which reads reported paths alone. One that is asked for already is not
// asked for twice. Only this process knows of it: it is lost when that stops.
func (s *Scanner) ask(library, job string, by model.ScanBy) {
	if _, is := s.asked.LoadOrStore(library, true); is {
		return
	}
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		over := false
		for !over {
			select {
			case <-s.life.Done():
				s.asked.Delete(library)
				return
			case <-time.After(min(s.scheduleEvery, askedEvery)):
			}
			j, err := s.st.GetScanJob(s.life, job)
			over = err == nil && (j == nil || j.Status != "running")
		}
		// A full scan that began since reads what was asked for: one another
		// instance was asked for, or the one for a folder that was added.
		since, err := s.st.ScannedSince(s.life, library, job)
		s.asked.Delete(library)
		if err == nil && !since {
			_, err = s.start(s.life, library, by)
		}
		if err != nil {
			logf("scanner: the scan of the library %q that %s asked for could not be started: %v", library, by.StartedBy, err)
		}
	}()
}

// askedEvery is how often it is looked whether the scan that a full one waits for
// has ended.
const askedEvery = time.Second

// isAsked reports whether a full scan of the library waits for the one that runs.
func (s *Scanner) isAsked(library string) bool {
	_, is := s.asked.Load(library)
	return is
}

// run sets the scan of the job, which has started, to work.
func (s *Scanner) run(jobID string, sc *scan) {
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		defer s.wake()
		s.runLibrary(jobID, sc)
	}()
}

// runLibrary is the scan sc of the job, from its start to its end.
func (s *Scanner) runLibrary(jobID string, sc *scan) {
	id := sc.library
	ctx, cancel := context.WithCancelCause(s.life)
	defer cancel(nil)
	rec := &recorder{st: s.st, job: jobID, lost: func() { cancel(errLost) }}
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(s.listEvery):
				rec.flush(ctx)
			}
		}
	}()
	last := time.Now()
	sc.rec, sc.firsts = rec, id == ""
	sc.beat = func() {
		if time.Since(last) < s.beat {
			return
		}
		last = time.Now()
		if runs, _ := s.st.ScanRuns(ctx, jobID); !runs {
			cancel(errLost)
		}
	}
	res, err := s.walkScan(ctx, sc)
	if err != nil && sc.failed != nil {
		sc.failed()
	} else if err == nil && sc.again != nil && len(res.again) > 0 {
		sc.again(res.again)
	}
	lost := errors.Is(context.Cause(ctx), errLost)
	stopped := s.life.Err() != nil
	cancel(nil)
	<-flushed
	if lost {
		logf("scanner: scan %s of the library %q stopped: it was taken for lost, and its job is failed", jobID, id)
		return
	}
	end := context.WithoutCancel(ctx)
	if stopped {
		err = errStopped
	}
	rec.flush(end)
	rec.giveUp()
	if err := s.st.EndScan(end, jobID, rec.total(), resultOf(jobID, res, err)); err != nil {
		logf("scanner: how scan %s ended could not be kept: %v", jobID, err)
	}
	if !stopped {
		s.scanWhatCame(end, sc)
	}
}

// resultOf is how a scan ended, as its job says it.
func resultOf(jobID string, res scanResult, err error) store.ScanJobResult {
	if res.unreported > 0 {
		logf("scanner: the report of scan %s holds %d entries; %d more are in the log above", jobID, len(res.report),
			res.unreported)
	}
	r := store.ScanJobResult{Status: "done", FilesSeen: res.filesSeen, ItemsInserted: res.itemsInserted,
		ItemsUpdated: res.itemsUpdated, Report: res.report}
	msg := ""
	switch {
	case err != nil:
		r.Status, msg = "failed", err.Error()
	case res.failed == 1:
		msg = "1 file could not be taken in; the log names each"
	case res.failed > 1:
		msg = fmt.Sprintf("%d files could not be taken in; the log names each", res.failed)
	}
	if msg != "" {
		msg = valid(msg)
		r.ErrorMessage = &msg
	}
	return r
}

// scanWhatCame scans the library again when it was given a folder while its
// scan ran: the scan asked for it then was answered with that one, which does
// not know the folder. It is asked once the job has ended, so that none is lost.
// A scan that failed before it read the folders knows none that came: the next
// would fail as it did, and start another.
func (s *Scanner) scanWhatCame(ctx context.Context, sc *scan) {
	if sc.library == "" || !sc.read {
		return
	}
	now, err := store.AddedFolders(ctx, s.st.Pool())
	if err != nil {
		return
	}
	came := slices.ContainsFunc(now, func(f store.AddedFolder) bool {
		return f.LibraryID == sc.library && !slices.ContainsFunc(sc.added, func(o store.AddedFolder) bool { return o.ID == f.ID })
	})
	if !came && !sc.first {
		all, err := s.st.Libraries(ctx, sc.library)
		came = err == nil && len(all) == 1 && all[0].First
	}
	if came {
		if _, err := s.TriggerLibrary(ctx, sc.library, model.ScanByFolder); err != nil {
			logf("scanner: the library %s was given a folder while it was scanned, and no scan of it could be started: %v", sc.library, err)
		}
	}
}

// Stop ends the scans this process runs, each saying InterruptedReason, and
// waits for them as long as wait; the job of one that hangs is failed all the
// same. No other starts after it.
func (s *Scanner) Stop(wait time.Duration) {
	s.stop()
	over := make(chan struct{})
	go func() { s.running.Wait(); close(over) }()
	select {
	case <-over:
	case <-time.After(wait):
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if _, err := s.st.FailScansOf(ctx, s.runner, InterruptedReason); err != nil {
		logf("scanner: the scans that ran as the service stopped could not be failed: %v", err)
	}
}

// How often the scans kept long enough are looked for, and how many rows are
// deleted at a time, with how long a pause between.
const (
	dropEvery = time.Hour
	dropRows  = 5000
	dropPause = 200 * time.Millisecond
)

// DropOldScans deletes, every hour until ctx ends, the scans that are kept no
// longer (store.DropOldScans).
func (s *Scanner) DropOldScans(ctx context.Context) {
	for {
		if n, err := s.st.DropOldScans(ctx, dropRows, dropPause); err != nil && ctx.Err() == nil {
			logf("scanner: the scans of more than 90 days ago could not be deleted: %v", err)
		} else if n > 0 {
			logf("scanner: %d scans of more than 90 days ago are deleted", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(dropEvery):
		}
	}
}

// A scan lists maxListed files at most, writes them listBatch at a time and at
// least every listEvery, and holds heldBack of them at most that could not be
// written yet.
const (
	maxListed = 100000
	listBatch = 500
	listEvery = 5 * time.Second
	heldBack  = 10 * listBatch
)

// recorder counts and lists the files of a scan. The files it holds are written
// by the scan once there are listBatch of them, and by a goroutine of their own
// in between, so that they are written also while the scan is at one file for
// long.
type recorder struct {
	st   *store.Store
	job  string
	lost func()

	mu      sync.Mutex
	counts  store.ScanCounts
	written int32
	files   []store.ScanFile
	said    store.ScanCounts // the counts as the job has them
}

// valid is s with what is no UTF-8 in it replaced: a disk holds names in other
// encodings, and the database takes none.
func valid(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }

// add counts the file f, and lists it unless there are too many.
func (r *recorder) add(ctx context.Context, f store.ScanFile) {
	f.Folder, f.Path = valid(f.Folder), valid(f.Path)
	if f.Reason != nil {
		why := valid(*f.Reason)
		f.Reason = &why
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch f.Outcome {
	case model.ScanAdded:
		r.counts.Added++
	case model.ScanChanged:
		r.counts.Changed++
	case model.ScanGone:
		r.counts.Gone++
	case model.ScanPassed:
		r.counts.PassedOver++
	}
	if int(r.written)+len(r.files) >= maxListed || len(r.files) >= heldBack {
		r.counts.Unlisted++
		return
	}
	if r.files = append(r.files, f); len(r.files)%listBatch == 0 {
		r.write(ctx)
	}
}

// saw keeps how many files the scan met so far.
func (r *recorder) saw(n int32) {
	r.mu.Lock()
	r.counts.Seen = n
	r.mu.Unlock()
}

func (r *recorder) total() store.ScanCounts {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counts
}

// flush writes what is not written yet.
func (r *recorder) flush(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.write(ctx)
}

// giveUp counts what could not be written by the scan's end as not listed.
func (r *recorder) giveUp() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counts.Unlisted += int32(len(r.files))
	r.files = nil
}

func (r *recorder) write(ctx context.Context) {
	if len(r.files) == 0 && r.counts == r.said {
		return
	}
	switch runs, err := r.st.ListScanFiles(ctx, r.job, r.counts, r.written, r.files); {
	case err != nil:
		if ctx.Err() == nil {
			logf("scanner: %d files of scan %s could not be listed yet: %v", len(r.files), r.job, err)
		}
	case !runs:
		r.lost()
	default:
		r.written += int32(len(r.files))
		r.files, r.said = r.files[:0], r.counts
	}
}

// lists lists the file at path of the scan.
func (r *scanResult) lists(ctx context.Context, path, outcome, kind string, item, reason *string) {
	if r.rec == nil {
		return
	}
	folder, rel := r.xs.placeOf(path)
	r.rec.add(ctx, store.ScanFile{Folder: folder, Path: rel, Outcome: outcome, Kind: kind, ItemID: item, Reason: reason})
}

// passes lists the file at path as passed over, for the kind's own reason.
func (r *scanResult) passes(ctx context.Context, path, kind string, item *string) {
	if kind == model.ScanUnreadable {
		r.tryAgain(path)
	}
	r.lists(ctx, path, model.ScanPassed, kind, item, nil)
}

// passesFolder lists a folder of the library as passed over: name is what the
// catalog writes it as.
func (r *scanResult) passesFolder(ctx context.Context, name string) {
	if r.away == nil {
		r.away = map[string]bool{}
	}
	r.away[name] = true
	if r.rec != nil {
		r.rec.add(ctx, store.ScanFile{Path: name, Outcome: model.ScanPassed, Kind: model.ScanFolderUnavailable})
	}
}

// placeOf is the folder of a library the file at path lies in, as the catalog
// writes it, "" for the default folder, and the path inside it.
func (w *walkState) placeOf(path string) (folder, rel string) {
	if f, rel, ok := w.folderOf(path); ok {
		return f.name, rel
	}
	if library.Within(w.root, path) {
		return "", strings.TrimPrefix(strings.TrimPrefix(path, strings.TrimSuffix(w.root, "/")), "/")
	}
	return "", path
}
