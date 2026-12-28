package scanner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zaentrum/katalog-manager/internal/folderwatch"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Scans as files arrive (change L.C8 of the specification): the instance that
// starts the scans by itself (schedule.go) has the folders of each library with
// the scan mode watch watched too, and of an install without a library the
// default folder. What is reported and then quiet for scan.settle is scanned
// together, as one scan of these paths alone (walkPaths). A library whose
// folders can't be watched says so, with why, and is scanned in full again and
// again, the seldomer the longer that takes (library.NextScan); one whose watch
// began is once, as nothing said what happened before.
//
// Each library's folders are watched by a goroutine of their own: a disk that
// hangs holds up neither the others nor the lock.

// Why a library is not watched (the specification's section Words). watchSilent
// names the folder as the catalog writes it.
const (
	watchSilent  = "The storage of %s doesn't report changes. The library is scanned at intervals instead."
	watchTooMany = "The system can't watch this many folders. The library is scanned at intervals instead."
	watchAway    = "A folder can't be reached. The library is scanned at intervals instead."
	watchLost    = "Reports of changes were lost. The library is scanned at intervals instead."
)

// watchAgain is how long folders that can't be watched rest before it is tried
// again, unless they change. A folder that is away is looked for each time.
const watchAgain = time.Hour

// Folders whose reports were lost are watched anew after lossWait, and after
// twice as long each time it happens again: each new watch reads the name of
// every folder. Once no report was lost for lossForgotten since they could be
// watched again it is lossWait again.
const (
	lossWait      = time.Minute
	lossForgotten = time.Hour
)

// losses is when reports were lost last, and how long the folders rest for it.
type losses struct {
	at   time.Time
	rest time.Duration
}

// add takes a loss in. The folders rest no longer than most.
func (l *losses) add(now time.Time, most time.Duration) {
	if l.rest == 0 || now.Sub(l.at) >= l.rest+lossForgotten {
		l.rest = lossWait
	} else {
		l.rest *= 2
	}
	l.at, l.rest = now, min(l.rest, most)
}

// over reports whether the folders have rested, or the clock was set back
// meanwhile: by more than the little one look's time may lie before another's.
func (l *losses) over(now time.Time) bool {
	return now.Sub(l.at) >= l.rest || l.at.Sub(now) > lossWait
}

// watchKnown is how long a scan the schedule owes a library waits at most for
// its watch to begin, so that one scan does for both.
const watchKnown = time.Minute

// libraryWatch is the watch of a library's folders, as its goroutine keeps it
// and the schedule reads it.
type libraryWatch struct {
	library string
	stop    context.CancelFunc
	// startup says that it began as this instance took over.
	startup bool

	mu sync.Mutex
	// is is the watch as it is, nil while that is not known yet; said is what the
	// catalog keeps of it.
	is, said *store.LibraryWatch
	w        *folderwatch.Watch
	// at is the schedule's time as it looked last, and looked when that was; most
	// is how long the folders rest at most after reports were lost: as long as the
	// library does between two full scans while it can't be watched.
	at, looked time.Time
	most       time.Duration
	// again are the files that a scan of reported paths could not take in or
	// read: the next such scan tries them again. They start none, as they may
	// fail each time.
	again []string
}

// look keeps the schedule's time, and how long the library rests.
func (l *libraryWatch) look(now time.Time, t store.ScanTime) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.at, l.looked, l.most = now, time.Now(), library.UnwatchedRest(t)
}

// time is the schedule's time now, and how long the folders rest at most.
func (l *libraryWatch) time() (now time.Time, most time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.at.Add(time.Since(l.looked)), l.most
}

// tryAgain keeps the paths for the next scan of reported ones.
func (l *libraryWatch) tryAgain(paths []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.again = append(l.again, paths...)
}

// withAgain is paths with those that are tried again, each once.
func (l *libraryWatch) withAgain(paths []string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	paths = append(paths, l.again...)
	l.again = nil
	slices.Sort(paths)
	return slices.Compact(paths)
}

// now sets what the watch is, and by which folders' reports, nil for none.
func (l *libraryWatch) now(is *store.LibraryWatch, w *folderwatch.Watch) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.is, l.w = is, w
}

// watchFolders keeps, for each library of times that is watched, one watch, and
// tells the catalog what each is. It starts the scans of what was reported. now
// is the schedule's time.
func (d *schedule) watchFolders(ctx context.Context, q store.Querier, times []store.ScanTime, now time.Time) error {
	ready, err := d.s.st.LibraryWatchesReady(ctx, q)
	if err != nil || !ready {
		return err
	}
	first := d.watches == nil
	if first {
		if err := store.ForgetLibraryWatches(ctx, q); err != nil {
			return err
		}
		d.watches = map[string]*libraryWatch{}
	}
	is := func(id string) *store.ScanTime {
		i := slices.IndexFunc(times, func(t store.ScanTime) bool { return t.Library == id && t.Mode == store.ScanModeWatch && t.Folders })
		if i < 0 {
			return nil
		}
		return &times[i]
	}
	for id, l := range d.watches {
		if is(id) == nil {
			l.stop()
			delete(d.watches, id)
			if err := store.SetLibraryWatch(ctx, q, id, nil); err != nil {
				return err
			}
		}
	}
	for _, t := range times {
		if is(t.Library) != nil && d.watches[t.Library] == nil {
			of, stop := context.WithCancel(d.s.life)
			l := &libraryWatch{library: t.Library, stop: stop, startup: first}
			l.look(now, t)
			d.watches[t.Library] = l
			go d.s.keepWatch(of, l)
		}
	}
	var settle time.Duration
	if len(d.watches) > 0 {
		settle = d.s.settleOf(ctx, q)
	}
	for id, l := range d.watches {
		t := is(id)
		l.look(now, *t)
		l.mu.Lock()
		now, said, w := l.is, l.said, l.w
		l.mu.Unlock()
		t.Watch = now
		if now == nil && said != nil {
			if err := store.SetLibraryWatch(ctx, q, id, nil); err != nil {
				return err
			}
			l.mu.Lock()
			l.said = nil
			l.mu.Unlock()
		}
		if now != nil && (said == nil || *now != *said) {
			if err := store.SetLibraryWatch(ctx, q, id, now); err != nil {
				return err
			}
			l.mu.Lock()
			l.said = now
			l.mu.Unlock()
			switch {
			case said != nil && said.State == now.State && said.Note == now.Note:
			case now.State == store.WatchOn:
				logf("scanner: the folders of the library %q are watched", id)
			default:
				logf("scanner: the folders of the library %q can't be watched: %s", id, now.Note)
			}
		}
		// The full scan someone asked for comes first, and reads what was reported.
		if w == nil || t.Runs || d.s.isAsked(id) {
			continue
		}
		paths := w.Take(settle)
		if len(paths) == 0 {
			continue
		}
		paths = l.withAgain(paths)
		job, started, err := d.s.st.StartScanOn(ctx, q, id, store.ScanOfChanges, model.ScanByWatch, d.s.runner)
		if err != nil || !started {
			w.Again(paths)
			if err != nil {
				return err
			}
			continue
		}
		t.Runs = true
		// What was reported is not reported again: when the scan fails the whole
		// library is read.
		d.s.run(job, &scan{library: id, by: model.ScanByWatch, paths: paths, failed: w.Lose, again: l.tryAgain})
		logf("scanner: scan %s of the library %q is started: %d paths changed", job, id, len(paths))
	}
	return nil
}

// dropWatches ends the watches.
func (d *schedule) dropWatches() {
	for _, l := range d.watches {
		l.stop()
	}
	d.watches = nil
}

// keepWatch watches the library's folders until ctx ends: anew when they are
// others than they were; after a rest when reports were lost (losses), as a
// folder whose own report was lost is not watched; and while they can't be
// watched again and again.
func (s *Scanner) keepWatch(ctx context.Context, l *libraryWatch) {
	var w *folderwatch.Watch
	var of []string
	var tried time.Time
	var lost losses
	rests := false // for the reports that were lost
	defer func() {
		l.now(nil, nil)
		if w != nil {
			w.Close()
		}
	}()
	// told says it, once the database says when; the next look asks again.
	told := func(state, note string) bool {
		at, err := s.st.Now(ctx)
		if err != nil {
			return false
		}
		l.now(&store.LibraryWatch{State: state, Note: note, Since: at}, w)
		s.wake()
		return true
	}
	why := ""
	for ; ; s.pause(ctx) {
		if ctx.Err() != nil {
			return
		}
		dirs, skip, away, names, err := s.foldersToWatch(ctx, l.library)
		if err != nil {
			continue // the catalog can't be asked now
		}
		key := slices.Concat(dirs, []string{""}, skip)
		if w != nil {
			rests = w.Lost()
			if !rests && w.Err() == nil && !away && slices.Equal(key, of) && w.Same() {
				continue
			}
			if rests {
				lost.add(l.time())
				logf("scanner: reports of what changed in the folders of the library %q were lost: they are watched anew in %s, and scanned in full then", l.library, lost.rest)
			}
			l.now(nil, nil)
			w.Close()
			w = nil
		} else if why != "" && why != watchAway && why != watchLost && slices.Equal(key, of) && time.Since(tried) < s.watchAgain {
			continue
		}
		if now, _ := l.time(); rests && slices.Equal(key, of) && !lost.over(now) {
			if why != watchLost && told(store.WatchUnavailable, watchLost) {
				why = watchLost
			}
			continue
		}
		rests = false
		said := why
		of, tried, why = key, time.Now(), watchAway
		if !away {
			w, err = s.openWatch(ctx, dirs, skip, watched)
			switch {
			case err == nil:
				why = ""
			case errors.Is(err, folderwatch.ErrTooMany):
				why = watchTooMany
			case errors.Is(err, folderwatch.ErrAway):
			case errors.Is(err, folderwatch.ErrSilent):
				why = fmt.Sprintf(watchSilent, names(err))
			case ctx.Err() == nil:
				why = fmt.Sprintf(watchSilent, names(err))
				logf("scanner: the folders of the library %q can't be watched: %v", l.library, err)
			}
		}
		if ctx.Err() != nil {
			return
		}
		if why == "" {
			if !told(store.WatchOn, "") { // since when is not known: begun again
				w.Close()
				w, of = nil, nil
			}
		} else if why != said {
			if !told(store.WatchUnavailable, why) {
				why = ""
			}
		}
	}
}

// pause waits until the watch is looked at again.
func (s *Scanner) pause(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(s.scheduleEvery):
	}
}

// foldersToWatch are the folders a full scan of the library ("": of an install
// without one) walks, and those inside them it leaves to other libraries. away
// says that one is on a volume that is not mounted, or that there is none. name
// is what the catalog writes the folder as that an error of the watch is of, the
// first when it says none.
func (s *Scanner) foldersToWatch(ctx context.Context, of string) (dirs, skip []string, away bool, name func(error) string, err error) {
	root, v2, first := s.cfg.NFSRoot, false, of == ""
	if set, err := library.ReadSettings(ctx, s.st.Pool()); err != nil {
		return nil, nil, false, nil, err
	} else if set.V2() {
		root, v2 = library.PathsOf(s.cfg).Arrivals, true
	}
	if of != "" {
		all, err := s.st.Libraries(ctx, of)
		if err != nil || len(all) == 0 {
			return nil, nil, false, nil, errors.Join(err, fmt.Errorf("the library %s is not there", of))
		}
		first = all[0].First
	}
	if root, err = filepath.Abs(root); err != nil {
		return nil, nil, false, nil, err
	}
	folders, ignored, err := s.addedFolders(ctx, root, v2)
	if err != nil {
		return nil, nil, false, nil, err
	}
	name = func(err error) string {
		dir := ""
		if silent := (*folderwatch.SilentError)(nil); errors.As(err, &silent) {
			dir = silent.Dir
		} else if len(dirs) > 0 {
			dir = dirs[0]
		}
		for _, f := range folders { // the longest path first
			if f.library == of && (dir == f.dir || library.Within(f.dir, dir)) {
				return f.name
			}
		}
		return "the default folder"
	}
	if first {
		dirs = append(dirs, root)
		// The arrivals of the further storages that are there. One that is away
		// ends no watch of the others, and once it is back its folder is another
		// to watch, which a full scan begins with.
		if v2 {
			for _, p := range library.PathsOf(s.cfg).Storages()[1:] {
				if d := s.cfg.Storages.ByID(p.StorageID()); d != nil && d.Connected() == nil {
					dirs = append(dirs, absOf(p.Arrivals))
				}
			}
		}
	}
	for _, f := range folders {
		switch {
		case f.library != of:
			skip = append(skip, f.dir)
		case f.outside || !first:
			dirs = append(dirs, f.dir)
		}
	}
	away = len(dirs) == 0 || slices.ContainsFunc(ignored, func(f ignoredFolder) bool { return f.library == of && f.unmounted })
	return dirs, skip, away, name, nil
}

// watched reports whether a scan looks at a file of that name, or at the video
// a subtitle or details file is of.
func watched(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return videoExts[ext] || audioExts[ext] || subExts[ext] || ext == detailsExt || processing.IsDiscImage(name)
}
