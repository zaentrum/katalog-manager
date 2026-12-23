package scanner

import (
	"context"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The scans the catalog starts by itself (change L.C7 of the specification): of
// a library with the scan mode schedule its interval after its last full scan
// ended, of one with watch every night at scan.nightly, and of an install
// without a library of the default folder, which makes the first ones. When one
// is due says library.NextScan. The same instance watches the folders of those
// with watch (watch.go), and scans them in full once their watch began, and every
// hour while they can't be watched.
//
// One instance of the service starts them, the one that holds the lock
// (store.ScansLock). It asks what is due and starts it over the lock's own
// connection, so that one that lost it starts nothing. They run one after the
// other, whichever instance runs them, the one due longest first: a night's scans
// do not all read the disks at once. A scan someone asks for waits for none.

// scheduleEvery is how often it is asked what is due, and lockPatience how long
// an answer over the lock's connection may take before it counts as lost.
const (
	scheduleEvery = 15 * time.Second
	lockPatience  = 10 * time.Second
)

// schedule is what an instance keeps of the scans it starts by itself.
type schedule struct {
	s     *Scanner
	lock  *store.ScansLock
	leads bool
	ready bool
	// saidNight and saidLost are what the log said last, so that it says a thing
	// once.
	saidNight, saidLost string
	// since is when it took the lock, and watches are those of the libraries it
	// watches (watch.go), nil before it began.
	since   time.Time
	watches map[string]*libraryWatch
}

// RunSchedule starts the scans that are due, in one instance of the service at
// a time, until ctx ends or the scanner stops.
func (s *Scanner) RunSchedule(ctx context.Context) {
	s.running.Add(1)
	defer s.running.Done()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(s.life, cancel)()
	d := &schedule{s: s}
	defer d.drop()
	for {
		d.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-s.woken:
		case <-time.After(s.scheduleEvery):
		}
	}
}

// wake has the schedule look again now: a scan ended, and the next may start.
func (s *Scanner) wake() {
	select {
	case s.woken <- struct{}{}:
	default:
	}
}

// drop ends the watches and gives the lock back.
func (d *schedule) drop() {
	d.dropWatches()
	if d.lock != nil {
		d.lock.Close()
	}
	d.lock, d.leads = nil, false
}

// look takes the lock unless another instance has it, and starts the scan that
// is due longest. An error over the lock's connection gives the lock up: the
// next look begins again.
func (d *schedule) look(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	asked, cancel := context.WithTimeout(ctx, lockPatience)
	defer cancel()
	err := d.startDue(asked)
	if err == nil {
		d.saidLost = ""
		return
	}
	led := d.leads
	d.drop()
	if ctx.Err() != nil {
		return
	}
	if led {
		logf("scanner: the lock of the scans the catalog starts by itself is lost: %v", err)
	} else if d.saidLost != err.Error() {
		logf("scanner: the scans the catalog starts by itself can't be started now: %v", err)
	}
	d.saidLost = err.Error()
}

func (d *schedule) startDue(ctx context.Context) error {
	s := d.s
	if d.lock == nil {
		lock, err := s.st.OpenScansLock(ctx)
		if err != nil {
			return err
		}
		d.lock = lock
	}
	if has, err := d.lock.Take(ctx); err != nil || !has {
		return err
	}
	q := d.lock.Q()
	if !d.ready {
		ready, err := store.ScansReady(ctx, q)
		if err != nil || !ready {
			return err
		}
		d.ready = true
	}
	night, why, err := library.ReadNightly(ctx, q)
	if err != nil {
		return err
	}
	if why != "" && why != d.saidNight {
		logf("scanner: %s", why)
	}
	d.saidNight = why
	if !d.leads {
		d.leads, d.since = true, time.Now()
		logf("scanner: this instance starts the scans the catalog starts by itself; the nightly ones at %s (%s)", night.At, time.Now().In(s.zone).Format("MST"))
	}
	times, err := s.st.ScanTimes(ctx, q)
	if err != nil {
		return err
	}
	now := s.clock(times.Now).In(s.zone)
	if err := d.watchFolders(ctx, q, times.Of, now); err != nil || times.Busy {
		return err
	}
	var due *store.ScanTime
	var since time.Time
	for i, t := range times.Of {
		if t.Watch == nil && d.watches[t.Library] != nil && time.Since(d.since) < watchKnown {
			continue // the watch begins: a scan after it does for the night too
		}
		at, _, ok := library.NextScan(t, now, night)
		if ok && !t.Runs && !at.After(now) && (due == nil || at.Before(since)) {
			due, since = &times.Of[i], at
		}
	}
	if due == nil {
		return nil
	}
	_, by, _ := library.NextScan(*due, now, night)
	l := d.watches[due.Library]
	if l != nil && l.startup && by == model.ScanByWatch {
		by = model.ScanByStartup
	}
	id, started, err := s.st.StartScanOn(ctx, q, due.Library, store.ScanOfAll, by, s.runner)
	if err != nil || !started { // not started: someone's began meanwhile
		return err
	}
	if l != nil {
		l.startup = false
	}
	s.run(id, &scan{library: due.Library, by: by})
	logf("scanner: scan %s of the library %q is started by %s, due since %s", id, due.Library, by.StartedBy, since.Format(time.RFC3339))
	return nil
}
