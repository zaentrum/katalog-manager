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
		"not known yet":                       {at(10, 3, 0), at(10, 3, 20), false, false, nil, at(11, 3, 0), model.ScanByNightly},
		"watched, not scanned since":          {at(10, 3, 0), at(10, 3, 20), false, false, on(at(10, 11, 0)), at(10, 11, 0), model.ScanByWatch},
		"watched, scanned just before":        {at(10, 11, 50), at(10, 11, 58), false, false, on(at(10, 11, 59)), at(10, 12, 8), model.ScanByWatch},
		"the watch began during the scan":     {at(10, 11, 0), at(10, 11, 30), false, false, on(at(10, 11, 10)), at(10, 11, 40), model.ScanByWatch},
		"watched, scanned since":              {at(10, 11, 1), at(10, 11, 30), false, false, on(at(10, 11, 0)), at(11, 3, 0), model.ScanByNightly},
		"watched, the scan since failed":      {at(9, 3, 0), at(10, 11, 30), true, false, on(at(10, 11, 0)), at(10, 12, 30), model.ScanByWatch},
		"watched, never scanned":              {nil, nil, false, false, on(at(10, 2, 0)), at(10, 2, 0), model.ScanByWatch},
		"watched, last night missed":          {at(9, 3, 0), at(9, 3, 20), false, false, on(at(10, 11, 0)), at(10, 3, 0), model.ScanByNightly},
		"watched, being scanned":              {at(10, 3, 0), at(10, 3, 20), false, true, on(at(10, 11, 0)), at(11, 3, 0), model.ScanByNightly},
		"unavailable, an hour after the last": {at(10, 11, 20), at(10, 11, 30), false, false, off, at(10, 12, 30), model.ScanBySchedule},
		"unavailable, long after the last":    {at(10, 3, 0), at(10, 3, 20), false, false, off, at(10, 11, 0), model.ScanBySchedule},
		"unavailable, before the night":       {at(11, 1, 30), at(11, 2, 30), false, false, off, at(11, 3, 0), model.ScanByNightly},
	} {
		x := store.ScanTime{Mode: store.ScanModeWatch, Changed: *at(1, 0, 0), Folders: true, Runs: c.runs, Began: c.began, Ended: c.ended, Failed: c.failed, Watch: c.watch}
		if got, by, ok := NextScan(x, now, Nightly{At: DefaultScanNightly}); !ok || !got.Equal(*c.want) || by != c.by {
			t.Errorf("%s: %s by %q, want %s by %q", what, got, by.StartedBy, c.want, c.by.StartedBy)
		}
	}
}
