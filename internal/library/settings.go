package library

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The settings of the library, read from the settings table on every use, as
// extras.scan is: a deployment switches an environment by setting them, and
// one that sets none keeps the legacy layout and every original.
const (
	// SettingLayout is legacy (the default) or v2: with v2 the worker
	// records hand the workers the library's paths, the scanner walks
	// ARRIVALS_ROOT and the projector writes the record's projections.
	SettingLayout = "library.layout"
	// SettingOriginals is keep (the default) or delete-after-package: the
	// retire job's policy.
	SettingOriginals = "library.originals"
	// SettingRetireDelay is how long a version is complete at least before
	// the original it was made from is retired (10m).
	SettingRetireDelay = "library.retire.delay"
	// SettingRetireRate is how many originals the retire job retires a
	// minute at most (30).
	SettingRetireRate = "library.retire.rate"
	// SettingVerify is how a version is verified before its original is
	// retired: full (every file's hash, the default) or chain.
	SettingVerify = "library.verify"
	// SettingVerifyMaxAge is how recent a full verification may be for the
	// chain alone to do (30d).
	SettingVerifyMaxAge = "library.verify.maxAge"
	// SettingVerifyNew is whether the verifier verifies in full each complete
	// version no one verified yet: on (the default) or off.
	SettingVerifyNew = "library.verify.new"
	// SettingSupersededGrace is how long a superseded version stays before it
	// is removed (24h).
	SettingSupersededGrace = "library.superseded.grace"
	// SettingTrashGrace is how long a retired original stays in the trash
	// (24h); 0 unlinks it at once.
	SettingTrashGrace = "library.trash.grace"
	// SettingReencodeRate is how many titles of the re-encode queue the
	// sweep sends a pass at most (4); 0 sends none.
	SettingReencodeRate = "library.reencode.rate"
	// SettingReencodeInflight is how many titles of the queue may be sent and
	// not done at once (4): the sweep sends no more while they are encoded.
	SettingReencodeInflight = "library.reencode.inflight"
	// SettingReencodeWindow is when the queue is sent, "HH:MM-HH:MM" in the
	// service's local time ("23:00-07:00" crosses midnight); empty, any time.
	SettingReencodeWindow = "library.reencode.window"
	// SettingRetireList is what an admin's list of originals to retire may
	// do (retireOriginals): off (no list runs, and one that runs stops),
	// dry-run (the default: a list says what it would retire, and retires
	// none) or on (a run retires the titles a dry run found it would).
	SettingRetireList = "library.retire.list"
	// SettingRetireListMaxAge is how long a dry run's word on its titles
	// holds for a run of them (24h): a run of an older dry run is refused,
	// and a title its dry run checked longer ago is not retired.
	SettingRetireListMaxAge = "library.retire.list.maxAge"
	// SettingSupersededDelay is how long the master of an original another
	// file took the place of (superseded) is complete at least before the
	// retire job retires that original (7d), so that a wrong file given in
	// its place can still be taken back: counted from the master's
	// completion, then the trash's grace as for any retired original.
	SettingSupersededDelay = "library.superseded.delay"
	// SettingSupersededAccept is what the retire job may give up of a
	// superseded original against its title's master (the deletion gate's
	// names, by commas or spaces) before it retires it on its own:
	// DefaultSupersededAccept unless it says otherwise, "none" nothing. It
	// narrows what the master spec drops by design (SpecDropped), never
	// widens it: a value with a name beyond that is refused when it is set
	// (CheckSetting), and one stored accepts nothing, a problem of the
	// settings. A loss of the spec's the setting leaves out holds the original for
	// an admin (decideSupersededOriginal); any other keeps it until a master
	// carries it. maxAudioChannels is given up only while the master keeps a
	// stereo track, dolbyVision only while it keeps the HDR.
	SettingSupersededAccept = "library.superseded.accept"
	// SettingReplaceClients names the addons that may give a title another
	// file (replaceSource), and have its old original go: the OIDC clients
	// of their service accounts (a token's azp), separated by commas or
	// spaces. None by default: an addon not named is refused (FORBIDDEN),
	// whatever its role.
	SettingReplaceClients = "library.replace.clients"
	// SettingMoveRate is the most that is read or written in a second while a
	// title moves to another storage, in MiB (40); 0 is no limit.
	SettingMoveRate = "library.move.rate"
	// SettingMoveWindow is when titles move, "HH:MM-HH:MM" in the service's
	// local time ("23:00-07:00" crosses midnight); empty, any time.
	SettingMoveWindow = "library.move.window"
	// SettingVerifyAgain is after how many days each title's files are read
	// again and compared with their record: whole days, 0 to 3650; 0, the
	// default, is never.
	SettingVerifyAgain = "library.verify.again"
)

// The values of the settings.
const (
	LayoutLegacy     = "legacy"
	LayoutV2         = "v2"
	OriginalsKeep    = "keep"
	OriginalsDelete  = "delete-after-package"
	VerifyFull       = "full"
	VerifyChain      = "chain"
	VerifyNewOn      = "on"
	VerifyNewOff     = "off"
	RetireListOff    = "off"
	RetireListDryRun = "dry-run"
	RetireListOn     = "on"
	defaultRetireNum = 30
	defaultReencode  = 4
	defaultMoveRate  = 40
	mostMoveRate     = 1 << 20 // a TiB a second
	mostVerifyAgain  = 3650    // days
)

// ParseSupersededAccept reads a value of library.superseded.accept: the
// names it accepts (none for "none"), or why it can't be one, "" when it
// can. It narrows what the master spec drops by design (SpecDropped), never
// widens it: a name the list doesn't hold, a name of the gate beyond it or
// one of no gate at all, makes the value one it can't be.
func ParseSupersededAccept(v string) ([]string, string) {
	v = strings.TrimSpace(v)
	if strings.EqualFold(v, "none") {
		return []string{}, ""
	}
	var names, beyond []string
	for _, n := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		switch {
		case !slices.Contains(SpecDropped, n):
			beyond = append(beyond, n)
		case !slices.Contains(names, n):
			names = append(names, n)
		}
	}
	if len(beyond) > 0 {
		return nil, fmt.Sprintf("names of what the master spec drops by design (%s), by commas, or none: it narrows "+
			"that, never widens it, and %s is none of them", strings.Join(SpecDropped, ", "), strings.Join(beyond, ", "))
	}
	return names, ""
}

// SettingScanSettle is how long a new file has to stay as it is before a scan
// takes it in, so that one still being copied is left alone: a duration from 0,
// which takes it in at once, to MaxScanSettle; DefaultScanSettle without one.
const (
	SettingScanSettle = "scan.settle"
	DefaultScanSettle = 60 * time.Second
	MaxScanSettle     = time.Hour
)

// SettingScanSidecars is whether a scan reads the files beside a title: on,
// the default, or off. Migration 071 writes off where the catalog holds titles
// already.
const SettingScanSidecars = "scan.sidecars"

// ScanSidecarsOn reads a value of scan.sidecars. Only a value that says off
// turns it off; said reports whether value is one the setting takes.
func ScanSidecarsOn(value string) (on, said bool) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "on", "true", "yes", "1":
		return true, true
	case "off", "false", "no", "0":
		return false, true
	}
	return true, false
}

// ScanSidecars reports whether a scan reads the files beside a title, as q
// reads the setting.
func ScanSidecars(ctx context.Context, q store.Querier) (bool, error) {
	set, err := store.SettingByKey(ctx, q, SettingScanSidecars)
	if err != nil || set == nil {
		return true, err
	}
	on, _ := ScanSidecarsOn(set.ValueText)
	return on, nil
}

// CheckSetting says why value can't be the value of the setting key, nil when
// it can: a setting a reader would read as other than it is meant is refused
// when it is set (library.superseded.accept, library.move.rate,
// library.move.window, library.verify.again, scan.settle, scan.nightly,
// scan.sidecars).
func CheckSetting(key, value string) error {
	switch v := strings.TrimSpace(value); {
	case v == "":
	case strings.TrimSpace(key) == SettingMoveRate:
		if _, err := parseMoveRate(v); err != nil {
			return fmt.Errorf("%s can't be %q: it is a number of MiB a second, 0 for no limit", SettingMoveRate, value)
		}
	case strings.TrimSpace(key) == SettingMoveWindow:
		if _, err := ParseWindow(v); err != nil {
			return fmt.Errorf("%s can't be %q: it is empty for any time, or two times of day, as 23:00-07:00", SettingMoveWindow, value)
		}
	case strings.TrimSpace(key) == SettingVerifyAgain:
		if _, err := parseVerifyAgain(v); err != nil {
			return fmt.Errorf("%s can't be %q: it is a number of days from 0 to %d, 0 for never", SettingVerifyAgain, value, mostVerifyAgain)
		}
	}
	if strings.TrimSpace(key) == SettingScanSidecars {
		if _, said := ScanSidecarsOn(value); !said {
			return fmt.Errorf("%s can't be %q: it is on or off", SettingScanSidecars, value)
		}
	}
	if strings.TrimSpace(key) == SettingScanSettle && strings.TrimSpace(value) != "" {
		if d, err := ParseDuration(value); err != nil || d > MaxScanSettle {
			return fmt.Errorf("%s can't be %q: it is a duration from 0 to 1 hour, as 60s", SettingScanSettle, value)
		}
	}
	if strings.TrimSpace(key) == SettingScanNightly && strings.TrimSpace(value) != "" {
		if _, err := ParseTimeOfDay(value); err != nil {
			return fmt.Errorf("%s can't be %q: it is a time of day, as 03:00", SettingScanNightly, value)
		}
	}
	if strings.TrimSpace(key) != SettingSupersededAccept || strings.TrimSpace(value) == "" {
		return nil
	}
	if _, why := ParseSupersededAccept(value); why != "" {
		return fmt.Errorf("%s can't be %q: it holds %s", SettingSupersededAccept, value, why)
	}
	return nil
}

func parseVerifyAgain(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err == nil && (n < 0 || n > mostVerifyAgain) {
		err = strconv.ErrRange
	}
	return n, err
}

func parseMoveRate(v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err == nil && (n < 0 || n > mostMoveRate) {
		err = strconv.ErrRange
	}
	return n, err
}

// DefaultSupersededAccept is what the retire job gives up of a superseded
// original on its own unless library.superseded.accept says otherwise: what
// the master spec drops by design (ADR-0015, SpecDropped), the losses that are
// accepted of any original.
var DefaultSupersededAccept = slices.Clone(SpecDropped)

// Settings are the library's settings as they are read.
type Settings struct {
	Layout       string
	Originals    string
	RetireDelay  time.Duration
	RetireRate   int
	Verify       string
	VerifyMaxAge time.Duration
	// VerifyNew is whether the verifier verifies new versions.
	VerifyNew bool
	// VerifyAgain is after how many days the titles' files are read again,
	// 0 for never.
	VerifyAgain     int
	SupersededGrace time.Duration
	TrashGrace      time.Duration
	// ReencodeRate, ReencodeInflight and ReencodeWindow are how the sweep
	// sends the re-encode queue (migration 043).
	ReencodeRate     int
	ReencodeInflight int
	ReencodeWindow   string
	// RetireList is what an admin's list of originals to retire may do:
	// RetireListOff, RetireListDryRun or RetireListOn.
	RetireList string
	// RetireListMaxAge is how long a dry run's word on a title holds.
	RetireListMaxAge time.Duration
	// ReplaceClients are the clients of the addons that may replace a
	// title's file (library.replace.clients); none by default.
	ReplaceClients []string
	// SupersededDelay is how long a superseded original's master is
	// complete at least before the original is retired.
	SupersededDelay time.Duration
	// SupersededAccept is what the retire job may give up of a superseded
	// original against its master on its own (library.superseded.accept).
	SupersededAccept []string
	// MoveRate is how many MiB a second a move reads and writes at most, 0
	// for no limit, and MoveWindow when titles move.
	MoveRate   int
	MoveWindow string
	// Problems says of each setting that could not be read what it held and
	// what is used instead.
	Problems []string
}

// Defaults are the settings of a catalog that sets none.
func Defaults() Settings {
	return Settings{Layout: LayoutLegacy, Originals: OriginalsKeep, RetireDelay: 10 * time.Minute,
		RetireRate: defaultRetireNum, Verify: VerifyFull, VerifyMaxAge: 30 * 24 * time.Hour, VerifyNew: true,
		SupersededGrace: 24 * time.Hour, TrashGrace: 24 * time.Hour,
		ReencodeRate: defaultReencode, ReencodeInflight: defaultReencode, RetireList: RetireListDryRun,
		RetireListMaxAge: 24 * time.Hour, SupersededDelay: 7 * 24 * time.Hour,
		SupersededAccept: slices.Clone(DefaultSupersededAccept), MoveRate: defaultMoveRate}
}

// V2 reports whether the environment runs the v2 layout.
func (s Settings) V2() bool { return s.Layout == LayoutV2 }

// RetriesVersions reports whether something reads a version whose check failed
// again by itself: the verifier, of new versions or of those checked a while ago.
func (s Settings) RetriesVersions() bool { return s.V2() && (s.VerifyNew || s.VerifyAgain > 0) }

// RetriesOriginals reports whether something reads a kept original whose check
// failed again by itself: the reading of those checked a while ago.
func (s Settings) RetriesOriginals() bool { return s.V2() && s.VerifyAgain > 0 }

// DeleteOriginals reports whether the retire job deletes originals.
func (s Settings) DeleteOriginals() bool { return s.Originals == OriginalsDelete }

// Querier reads rows: a pool or a transaction.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ReadSettings reads the library's settings: each key without the spaces
// around it, and of a key the table holds twice the row of the lowest id, as
// the workers' settings route reads them. A value that cannot be read is the
// default, said in Problems; one that is not set is the default.
func ReadSettings(ctx context.Context, q Querier) (Settings, error) {
	s := Defaults()
	rows, err := q.Query(ctx, `SELECT DISTINCT ON (btrim(key)) btrim(key), valuetext FROM com_nalet_katalog_settings
		WHERE btrim(key) LIKE 'library.%' ORDER BY btrim(key), id`)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return s, err
		}
		s.set(key, value)
	}
	return s, rows.Err()
}

// set takes the value of one setting.
func (s *Settings) set(key, value string) {
	v := strings.TrimSpace(value)
	if v == "" {
		return
	}
	bad := func(what string) {
		s.Problems = append(s.Problems, fmt.Sprintf("%s is %q, which is not %s", key, value, what))
	}
	lower := strings.ToLower(v)
	switch key {
	case SettingLayout:
		if lower == LayoutLegacy || lower == LayoutV2 {
			s.Layout = lower
		} else {
			bad("legacy or v2; the layout is legacy")
		}
	case SettingOriginals:
		if lower == OriginalsKeep || lower == OriginalsDelete {
			s.Originals = lower
		} else {
			bad("keep or delete-after-package; every original is kept")
		}
	case SettingVerify:
		if lower == VerifyFull || lower == VerifyChain {
			s.Verify = lower
		} else {
			bad("full or chain; a version is verified in full")
		}
	case SettingVerifyNew:
		if lower == VerifyNewOn || lower == VerifyNewOff {
			s.VerifyNew = lower == VerifyNewOn
		} else {
			bad("on or off; new versions are verified")
		}
	case SettingVerifyAgain:
		if n, err := parseVerifyAgain(v); err == nil {
			s.VerifyAgain = n
		} else {
			bad(fmt.Sprintf("a number of days from 0 to %d; no file is read again", mostVerifyAgain))
		}
	case SettingRetireRate:
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			s.RetireRate = n
		} else {
			bad(fmt.Sprintf("a number of originals a minute, 1 or more; it is %d", defaultRetireNum))
		}
	case SettingReencodeRate:
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			s.ReencodeRate = n
		} else {
			bad(fmt.Sprintf("a number of titles a pass, 0 or more; it is %d", defaultReencode))
		}
	case SettingReencodeInflight:
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			s.ReencodeInflight = n
		} else {
			bad(fmt.Sprintf("a number of titles, 1 or more; it is %d", defaultReencode))
		}
	case SettingRetireList:
		if lower == RetireListOff || lower == RetireListDryRun || lower == RetireListOn {
			s.RetireList = lower
		} else {
			bad("off, dry-run or on; a list only says what it would retire")
		}
	case SettingMoveRate:
		if n, err := parseMoveRate(v); err == nil {
			s.MoveRate = n
		} else {
			bad(fmt.Sprintf("a number of MiB a second, 0 or more; it is %d", defaultMoveRate))
		}
	case SettingMoveWindow:
		// kept as written: no title moves in a window that can't be read
		s.MoveWindow = v
		if _, err := ParseWindow(v); err != nil {
			bad("a window, HH:MM-HH:MM as 23:00-07:00; no title moves until it is one")
		}
	case SettingReencodeWindow:
		// kept as written: the sweep sends nothing of the queue in a window
		// it cannot read (ParseWindow), rather than at any time
		s.ReencodeWindow = v
		if _, err := ParseWindow(v); err != nil {
			bad("a window, HH:MM-HH:MM as 23:00-07:00; no title of the re-encode queue is sent until it is one")
		}
	case SettingRetireDelay, SettingVerifyMaxAge, SettingSupersededGrace, SettingTrashGrace, SettingSupersededDelay:
		d, err := ParseDuration(v)
		if err != nil {
			bad("a duration, as 10m, 24h or 30d; it is its default")
			return
		}
		switch key {
		case SettingRetireDelay:
			s.RetireDelay = d
		case SettingVerifyMaxAge:
			s.VerifyMaxAge = d
		case SettingSupersededGrace:
			s.SupersededGrace = d
		case SettingTrashGrace:
			s.TrashGrace = d
		case SettingSupersededDelay:
			s.SupersededDelay = d
		}
	case SettingRetireListMaxAge:
		if d, err := ParseDuration(v); err == nil && d > 0 {
			s.RetireListMaxAge = d
		} else {
			bad("a duration above 0, as 24h or 2d; it is 24h")
		}
	case SettingSupersededAccept:
		names, why := ParseSupersededAccept(v)
		if why != "" {
			// never read as everything: a value that can't be read accepts nothing
			s.SupersededAccept = []string{}
			bad(why + "; it accepts nothing until it is set again")
			return
		}
		s.SupersededAccept = names
	case SettingReplaceClients:
		s.ReplaceClients = nil
		for _, c := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
			if !slices.Contains(s.ReplaceClients, c) {
				s.ReplaceClients = append(s.ReplaceClients, c)
			}
		}
	}
}

// MayReplace reports whether the addon whose service account's client is
// client may replace a title's file (library.replace.clients).
func (s Settings) MayReplace(client string) bool {
	return client != "" && slices.Contains(s.ReplaceClients, client)
}

// DurationText writes d as the settings write one: "24h", "90m", "1h30m",
// whole days from two on as days ("30d").
func DurationText(d time.Duration) string {
	switch {
	case d == 0:
		return "0"
	case d >= 48*time.Hour && d%(24*time.Hour) == 0:
		return strconv.Itoa(int(d/(24*time.Hour))) + "d"
	}
	s := d.String() // 24h0m0s, 1h30m0s, 5m0s, 1m30s
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

var daysRE = regexp.MustCompile(`^(\d+)d(.*)$`)

// ParseDuration reads a duration as the settings write one: a Go duration
// ("90s", "10m", "24h"), days ("30d", "1d12h"), or 0. It is never negative.
func ParseDuration(v string) (time.Duration, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if v == "0" {
		return 0, nil
	}
	var d time.Duration
	if m := daysRE.FindStringSubmatch(v); m != nil {
		n, err := strconv.Atoi(m[1])
		if err != nil || n > 100000 {
			return 0, fmt.Errorf("%q is no duration", v)
		}
		d, v = time.Duration(n)*24*time.Hour, m[2]
		if v == "" {
			return d, nil
		}
	}
	rest, err := time.ParseDuration(v)
	if err != nil || rest < 0 {
		return 0, fmt.Errorf("%q is no duration", v)
	}
	return d + rest, nil
}

// Window is a daily span of the service's local time: from its start (in)
// to its end (out), which may be past midnight. A zero Window is any time.
type Window struct {
	set        bool
	start, end int // minutes since midnight
}

var windowRE = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)-([01]\d|2[0-3]):([0-5]\d)$`)

// ParseWindow reads a window as library.reencode.window writes one,
// "HH:MM-HH:MM"; "" is any time. A window whose start is its end is the whole
// day.
func ParseWindow(v string) (Window, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return Window{}, nil
	}
	m := windowRE.FindStringSubmatch(strings.ReplaceAll(v, " ", ""))
	if m == nil {
		return Window{}, fmt.Errorf("%q is no window: HH:MM-HH:MM, as 23:00-07:00", v)
	}
	at := func(h, mm string) int {
		hh, _ := strconv.Atoi(h)
		mi, _ := strconv.Atoi(mm)
		return hh*60 + mi
	}
	return Window{set: true, start: at(m[1], m[2]), end: at(m[3], m[4])}, nil
}

// Zoned is w as a reader in another zone reads it: each end with the offset
// from UTC that the zone w is read in (loc, the service's local time) has
// then, "23:00+01:00-07:00+01:00", "01:00Z-06:00Z" in UTC. The ends are those
// of the window that holds at now, else of the next one, so that a night the
// clocks change has the two offsets it has. False for any time: no window,
// or one that starts where it ends (the whole day).
func (w Window) Zoned(now time.Time, loc *time.Location) (string, bool) {
	if !w.set || w.start == w.end {
		return "", false
	}
	l := now.In(loc)
	from := l
	switch m := l.Hour()*60 + l.Minute(); {
	case w.start < w.end && m >= w.end:
		from = l.AddDate(0, 0, 1) // today's is over: tomorrow's is next
	case w.start > w.end && m < w.end:
		from = l.AddDate(0, 0, -1) // the one that began yesterday holds
	}
	to := from
	if w.start > w.end {
		to = from.AddDate(0, 0, 1)
	}
	at := func(d time.Time, minutes int) string {
		return time.Date(d.Year(), d.Month(), d.Day(), minutes/60, minutes%60, 0, 0, loc).Format("15:04Z07:00")
	}
	return at(from, w.start) + "-" + at(to, w.end), true
}

// Contains reports whether t, in the service's local time, lies in w.
func (w Window) Contains(t time.Time) bool {
	if !w.set || w.start == w.end {
		return true
	}
	l := t.Local()
	now := l.Hour()*60 + l.Minute()
	if w.start < w.end {
		return now >= w.start && now < w.end
	}
	return now >= w.start || now < w.end
}
