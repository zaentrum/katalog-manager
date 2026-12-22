package library

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// When the catalog scans a library by itself (change L.C7 of the
// specification): one with the scan mode schedule its interval after its last
// full scan ended, one with watch every night at scan.nightly.

// SettingScanNightly is when a library that is scanned as its files change is
// scanned in full each night: a time of day, HH:MM, in the server's local time
// (TZ); DefaultScanNightly without one.
const (
	SettingScanNightly = "scan.nightly"
	DefaultScanNightly = TimeOfDay(3 * 60)
)

// TimeOfDay is a time of day, in minutes since midnight.
type TimeOfDay int

func (d TimeOfDay) String() string { return fmt.Sprintf("%02d:%02d", int(d)/60, int(d)%60) }

var timeOfDayRE = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)

// ParseTimeOfDay reads a time of day as 03:00.
func ParseTimeOfDay(v string) (TimeOfDay, error) {
	m := timeOfDayRE.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return 0, fmt.Errorf("%q is no time of day", v)
	}
	hour, _ := strconv.Atoi(m[1])
	minute, _ := strconv.Atoi(m[2])
	return TimeOfDay(hour*60 + minute), nil
}

// on is the time of day on the day of at, days later, in at's zone. A day has
// one: of a time the clocks go through twice one of the two, and for one they
// leave out the time an hour beside it.
func (d TimeOfDay) on(at time.Time, days int) time.Time {
	return time.Date(at.Year(), at.Month(), at.Day()+days, int(d)/60, int(d)%60, 0, 0, at.Location())
}

// Last is the last time it was d at now, now itself included, in now's zone.
// Where the clocks leave out the midnight, the time beside it that on answers
// for a day may lie on the day before.
func (d TimeOfDay) Last(now time.Time) time.Time {
	for days := 1; ; days-- {
		if t := d.on(now, days); !t.After(now) {
			return t
		}
	}
}

// Next is the first time it is d after now, in now's zone.
func (d TimeOfDay) Next(now time.Time) time.Time {
	for days := 0; ; days++ {
		if t := d.on(now, days); t.After(now) {
			return t
		}
	}
}

// Nightly is the setting scan.nightly as it is read: the time of day, and since
// when it is that one, nil when that is not known.
type Nightly struct {
	At    TimeOfDay
	Since *time.Time
}

// ReadNightly reads scan.nightly. One that is no time of day is its default,
// and why says so.
func ReadNightly(ctx context.Context, q store.Querier) (n Nightly, why string, err error) {
	set, err := store.SettingByKey(ctx, q, SettingScanNightly)
	n.At = DefaultScanNightly
	if err != nil || set == nil {
		return n, "", err
	}
	n.Since = set.ModifiedAt
	if strings.TrimSpace(set.ValueText) == "" {
		return n, "", nil
	}
	at, err := ParseTimeOfDay(set.ValueText)
	if err != nil {
		return n, fmt.Sprintf("%s is %q, which is no time of day, as 03:00: %s is used", SettingScanNightly, set.ValueText, n.At), nil
	}
	n.At = at
	return n, "", nil
}

// NextScan is when the library of t is due for the next scan the catalog starts
// by itself, in the zone of now, and what that is started by; a time that is not
// after now is due. ok is false when there is none: for the scan mode manual, for
// a library without a folder, and with schedule while a scan of it runs, as the
// interval begins when that ends.
//
// A night that went by without a scan, as the service was down, is caught up
// once. It is only the last one, and none from before the library was changed or
// the setting was: a library that is given the mode watch at noon is not scanned
// for the night before. A scan that failed counts as one, so none is repeated
// at once.
func NextScan(t store.ScanTime, now time.Time, night Nightly) (at time.Time, by model.ScanBy, ok bool) {
	if !t.Folders {
		return time.Time{}, by, false
	}
	switch t.Mode {
	case store.ScanModeSchedule:
		switch {
		case t.Runs:
			return time.Time{}, by, false
		case t.Ended == nil:
			return t.Changed.In(now.Location()), model.ScanBySchedule, true
		}
		return t.Ended.Add(time.Duration(t.Interval) * time.Minute).In(now.Location()), model.ScanBySchedule, true
	case store.ScanModeWatch:
		last := night.At.Last(now)
		if !t.Runs && last.After(t.Changed) && (t.Ended == nil || last.After(*t.Ended)) && (night.Since == nil || last.After(*night.Since)) {
			return last, model.ScanByNightly, true
		}
		return night.At.Next(now), model.ScanByNightly, true
	}
	return time.Time{}, by, false
}
