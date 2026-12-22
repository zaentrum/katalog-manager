package library

import (
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Change L.C8 of the specification: the full scans of a library that is watched,
// besides the nightly one.
func TestLC8AWatchedLibraryIsScannedForWhatNothingReported(t *testing.T) {
	z := zone(t, "Europe/Zurich")
	at := func(day, hour, minute int) *time.Time { e := at(z, day, hour, minute); return &e }
	on := func(since *time.Time) *store.LibraryWatch {
		return &store.LibraryWatch{State: store.WatchOn, Since: *since}
	}
	off := &store.LibraryWatch{State: store.WatchUnavailable, Note: "why", Since: *at(10, 11, 0)}
	now := *at(10, 12, 0)
	for what, c := range map[string]struct {
		began, ended *time.Time
		failed, runs bool
		watch        *store.LibraryWatch
		want         *time.Time
		by           model.ScanBy
	}{
		"not known yet":                        {at(10, 3, 0), at(10, 3, 20), false, false, nil, at(11, 3, 0), model.ScanByNightly},
		"watched, not scanned since":           {at(10, 3, 0), at(10, 3, 20), false, false, on(at(10, 11, 0)), at(10, 11, 0), model.ScanByWatch},
		"watched, scanned just before":         {at(10, 11, 50), at(10, 11, 58), false, false, on(at(10, 11, 59)), at(10, 12, 8), model.ScanByWatch},
		"the watch began during the scan":      {at(10, 11, 0), at(10, 11, 30), false, false, on(at(10, 11, 10)), at(10, 11, 40), model.ScanByWatch},
		"watched, scanned since":               {at(10, 11, 1), at(10, 11, 30), false, false, on(at(10, 11, 0)), at(11, 3, 0), model.ScanByNightly},
		"watched, the scan since failed":       {at(9, 3, 0), at(10, 11, 30), true, false, on(at(10, 11, 0)), at(10, 12, 30), model.ScanByWatch},
		"watched, never scanned":               {nil, nil, false, false, on(at(10, 2, 0)), at(10, 2, 0), model.ScanByWatch},
		"watched, last night missed":           {at(9, 3, 0), at(9, 3, 20), false, false, on(at(10, 11, 0)), at(10, 3, 0), model.ScanByNightly},
		"watched, being scanned":               {at(10, 3, 0), at(10, 3, 20), false, true, on(at(10, 11, 0)), at(11, 3, 0), model.ScanByNightly},
		"unavailable, the last took 5 minutes": {at(10, 11, 25), at(10, 11, 30), false, false, off, at(10, 12, 30), model.ScanBySchedule},
		"unavailable, it took 6 minutes":       {at(10, 11, 24), at(10, 11, 30), false, false, off, at(10, 12, 30), model.ScanBySchedule},
		"unavailable, it took 30 minutes":      {at(10, 9, 0), at(10, 9, 30), false, false, off, at(10, 14, 30), model.ScanBySchedule},
		"unavailable, it took 2 hours":         {at(10, 3, 0), at(10, 5, 0), false, false, off, at(11, 1, 0), model.ScanBySchedule},
		"unavailable, it took 3 hours":         {at(10, 3, 0), at(10, 6, 0), false, false, off, at(11, 3, 0), model.ScanByNightly},
		"unavailable, long after the last":     {at(10, 3, 0), at(10, 3, 20), false, false, off, at(10, 11, 0), model.ScanBySchedule},
		"unavailable, before the night":        {at(10, 11, 0), at(10, 11, 58), false, false, off, at(10, 21, 38), model.ScanBySchedule},
		"unavailable, the last failed":         {at(10, 9, 0), at(10, 9, 30), true, false, off, at(11, 3, 0), model.ScanByNightly},
		"unavailable, never scanned":           {nil, nil, false, false, off, at(10, 3, 0), model.ScanByNightly},
		"unavailable, none finished":           {nil, at(10, 9, 30), true, false, off, at(11, 3, 0), model.ScanByNightly},
	} {
		x := store.ScanTime{Library: "films", Mode: store.ScanModeWatch, Changed: *at(1, 0, 0), Folders: true, Runs: c.runs, Began: c.began, Ended: c.ended, Failed: c.failed, Watch: c.watch}
		if got, by, ok := NextScan(x, now, Nightly{At: DefaultScanNightly}); !ok || !got.Equal(*c.want) || by != c.by {
			t.Errorf("%s: %s by %q, want %s by %q", what, got, by.StartedBy, c.want, c.by.StartedBy)
		}
	}

	// The last library is deleted at 11:00: the default folder waits for the
	// night, watched or not, and is as any other once it was scanned since.
	for _, c := range []struct{ ended, want *time.Time }{
		{nil, at(11, 3, 0)}, {at(10, 10, 0), at(11, 3, 0)}, {at(10, 11, 40), at(10, 11, 50)},
	} {
		x := store.ScanTime{Mode: store.ScanModeWatch, Changed: *at(10, 11, 0), Folders: true, Ended: c.ended, Watch: on(at(10, 11, 45))}
		if got, _, ok := NextScan(x, now, Nightly{At: DefaultScanNightly}); !ok || !got.Equal(*c.want) {
			t.Errorf("the last library is deleted, the default folder's last scan %v: %s, want %s", c.ended, got, c.want)
		}
	}
}
