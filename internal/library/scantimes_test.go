package library

import (
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Change L.C7 of the specification: when the catalog scans a library by itself.

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	z, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func at(z *time.Location, day, hour, minute int) time.Time {
	return time.Date(2026, 12, day, hour, minute, 0, 0, z)
}

func TestLC7WhenALibraryIsScannedNext(t *testing.T) {
	z := zone(t, "Europe/Zurich")
	long := at(z, 1, 12, 0)
	ended := func(day, hour, minute int) *time.Time { e := at(z, day, hour, minute); return &e }
	watch := func(changed time.Time, e *time.Time) store.ScanTime {
		return store.ScanTime{Mode: "watch", Interval: 60, Changed: changed, Folders: true, Ended: e}
	}
	every := func(minutes int32, e *time.Time) store.ScanTime {
		return store.ScanTime{Mode: "schedule", Interval: minutes, Changed: long, Folders: true, Ended: e}
	}
	runs := func(x store.ScanTime) store.ScanTime { x.Runs = true; return x }
	three := Nightly{At: DefaultScanNightly}
	for what, c := range map[string]struct {
		of    store.ScanTime
		now   time.Time
		night Nightly
		want  time.Time // zero: none
		by    model.ScanBy
	}{
		"by hand alone":              {store.ScanTime{Mode: "manual", Folders: true}, at(z, 10, 12, 0), three, time.Time{}, model.ScanBy{}},
		"no folder, watched":         {store.ScanTime{Mode: "watch"}, at(z, 10, 12, 0), three, time.Time{}, model.ScanBy{}},
		"no folder, on a schedule":   {store.ScanTime{Mode: "schedule", Interval: 1}, at(z, 10, 12, 0), three, time.Time{}, model.ScanBy{}},
		"the interval from the end":  {every(90, ended(10, 11, 0)), at(z, 10, 12, 0), three, at(z, 10, 12, 30), model.ScanBySchedule},
		"the interval is over":       {every(60, ended(10, 9, 0)), at(z, 10, 12, 0), three, at(z, 10, 10, 0), model.ScanBySchedule},
		"scheduled, never scanned":   {every(60, nil), at(z, 10, 12, 0), three, long, model.ScanBySchedule},
		"scheduled, being scanned":   {runs(every(60, ended(9, 9, 0))), at(z, 10, 12, 0), three, time.Time{}, model.ScanBy{}},
		"scanned last night":         {watch(long, ended(10, 3, 20)), at(z, 10, 12, 0), three, at(z, 11, 3, 0), model.ScanByNightly},
		"before tonight's hour":      {watch(long, ended(10, 3, 20)), at(z, 11, 2, 59), three, at(z, 11, 3, 0), model.ScanByNightly},
		"at tonight's hour":          {watch(long, ended(10, 3, 20)), at(z, 11, 3, 0), three, at(z, 11, 3, 0), model.ScanByNightly},
		"four nights missed":         {watch(long, ended(6, 3, 20)), at(z, 10, 12, 0), three, at(z, 10, 3, 0), model.ScanByNightly},
		"four nights caught up":      {watch(long, ended(10, 12, 10)), at(z, 10, 12, 11), three, at(z, 11, 3, 0), model.ScanByNightly},
		"watched since this morning": {watch(at(z, 10, 9, 0), ended(6, 3, 20)), at(z, 10, 12, 0), three, at(z, 11, 3, 0), model.ScanByNightly},
		"the hour set after it went by": {watch(long, ended(10, 3, 20)), at(z, 10, 12, 0),
			Nightly{At: 11 * 60, Since: ended(10, 11, 30)}, at(z, 11, 11, 0), model.ScanByNightly},
		"watched, being scanned":   {runs(watch(long, ended(6, 3, 20))), at(z, 10, 12, 0), three, at(z, 11, 3, 0), model.ScanByNightly},
		"no library, never looked": {watch(time.Time{}, nil), at(z, 10, 12, 0), three, at(z, 10, 3, 0), model.ScanByNightly},
	} {
		got, by, ok := NextScan(c.of, c.now, c.night)
		if ok != !c.want.IsZero() || !got.Equal(c.want) || by != c.by && ok {
			t.Errorf("%s: %s by %q (%v), want %s by %q", what, got, by.StartedBy, ok, c.want, c.by.StartedBy)
		}
	}
}

// The hour is the server's own: the same instant is before it in one zone and
// after it in another.
func TestLC7TheNightlyHourIsInTheServersZone(t *testing.T) {
	last := time.Date(2026, 12, 9, 22, 0, 0, 0, time.UTC)
	x := store.ScanTime{Mode: "watch", Changed: last.AddDate(0, 0, -9), Folders: true, Ended: &last}
	now := time.Date(2026, 12, 10, 2, 30, 0, 0, time.UTC)
	for name, due := range map[string]bool{"UTC": false, "Europe/Zurich": true, "America/New_York": false} {
		if got, _, _ := NextScan(x, now.In(zone(t, name)), Nightly{At: DefaultScanNightly}); !got.After(now) != due {
			t.Errorf("at 02:30 UTC the scan of 03:00 in %s is due %v: %s", name, !due, got)
		}
	}
}

// Every night has one scan, also where the clocks go forward over the hour or go
// through it twice, and where the server's clock is set back.
func TestLC7OneScanANightWhateverTheClocksDo(t *testing.T) {
	z := zone(t, "Europe/Zurich")
	for what, c := range map[string]struct {
		from time.Time
		back time.Duration // the clock is set back so far, once, after the second night's scan
	}{
		"an ordinary week":        {time.Date(2026, 12, 7, 12, 0, 0, 0, z), 0},
		"02:30 is left out":       {time.Date(2026, 3, 27, 12, 0, 0, 0, z), 0},
		"02:30 comes twice":       {time.Date(2026, 10, 23, 12, 0, 0, 0, z), 0},
		"the clock is an hour on": {time.Date(2026, 12, 7, 12, 0, 0, 0, z), time.Hour},
	} {
		ended := c.from
		x := store.ScanTime{Mode: "watch", Changed: c.from.AddDate(0, 0, -9), Folders: true, Ended: &ended}
		scans := 0
		for now, end := c.from, c.from.AddDate(0, 0, 4); now.Before(end); now = now.Add(time.Minute) {
			due, _, _ := NextScan(x, now, Nightly{At: 2*60 + 30})
			if due.After(now) {
				continue
			}
			e := now.Add(10 * time.Second)
			x.Ended, scans = &e, scans+1
			if scans == 2 {
				now = now.Add(-c.back)
			}
		}
		if scans != 4 {
			t.Errorf("%s: %d scans in four nights", what, scans)
		}
	}
}

// Where the clocks go forward at midnight that hour is left out: each night has
// one scan still, and the next is always after now.
func TestLC7OneScanANightWhereMidnightIsLeftOut(t *testing.T) {
	for name, from := range map[string]time.Time{
		"America/Santiago": time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC),
		"America/Havana":   time.Date(2026, 3, 5, 12, 0, 0, 0, time.UTC),
		"Atlantic/Azores":  time.Date(2026, 3, 26, 12, 0, 0, 0, time.UTC),
	} {
		for _, night := range []TimeOfDay{0, 30} {
			ended := from
			x := store.ScanTime{Mode: "watch", Changed: from.AddDate(0, 0, -9), Folders: true, Ended: &ended}
			scans := 0
			for now, end := from.In(zone(t, name)), from.AddDate(0, 0, 6); now.Before(end); now = now.Add(time.Minute) {
				if next, last := night.Next(now), night.Last(now); !next.After(now) || last.After(now) || !night.Last(next).Equal(next) {
					t.Fatalf("%s, %s: at %s the next is %s and the last %s", name, night, now, next, last)
				}
				if due, _, _ := NextScan(x, now, Nightly{At: night}); due.After(now) {
					continue
				}
				e := now.Add(10 * time.Second)
				x.Ended, scans = &e, scans+1
			}
			if scans != 6 {
				t.Errorf("%s, %s: %d scans in six nights", name, night, scans)
			}
		}
	}
}

func TestLC7TheSettingScanNightly(t *testing.T) {
	for v, want := range map[string]string{"03:00": "03:00", " 3:05 ": "03:05", "23:59": "23:59", "00:00": "00:00"} {
		if got, err := ParseTimeOfDay(v); err != nil || got.String() != want {
			t.Errorf("%q is read as %s, %v", v, got, err)
		}
	}
	for _, v := range []string{"24:00", "3", "03:60", "03:00:00", "3pm", "off", "-1:00"} {
		if err := CheckSetting(SettingScanNightly, v); err == nil {
			t.Errorf("%q can be set", v)
		}
	}
	for _, v := range []string{"", "03:00", "4:30"} {
		if err := CheckSetting(SettingScanNightly, v); err != nil {
			t.Errorf("%q can't be set: %v", v, err)
		}
	}
}
