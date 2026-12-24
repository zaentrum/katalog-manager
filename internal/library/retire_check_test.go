package library

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What an older deletion check said is no verdict of this one: a hold it
// wrote is looked at again, a deletion it let go and recorded is asked again
// before the file goes, and what it showed in a dry run is no review.

// olderChecks are the details of a retire step as earlier checks held one: the
// ones that wrote no number, and one of another number.
var olderChecks = []string{heldFor + rtVersion, heldFor + rtVersion + ", check 11", heldFor + rtVersion + ", check 17"}

// held has the fixture's retire step held with details.
func (f *retireFixture) held(t *testing.T, details string) {
	t.Helper()
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, createdat, modifiedat, item_id, step,
		status, attempts, error, details) VALUES (gen_random_uuid()::varchar, now(), now(), $1, 'retire', 'failed', 1, 'held', $2)
		ON CONFLICT (item_id, step) DO UPDATE SET status = 'failed', error = 'held', details = $2`, rtFilm, details)
}

func TestAHoldOfAnOlderCheckIsNoVerdict(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	due := func() bool {
		t.Helper()
		ids, err := f.r.dueSources(ctx, f.settings(t), time.Now(), 10)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Equal(ids, []string{rtSource})
	}
	f.held(t, HeldDetails(rtVersion))
	if due() {
		t.Error("one held by this check for the version there is due again")
	}
	for _, details := range olderChecks {
		f.held(t, details)
		if !due() {
			t.Errorf("one held %q is not due; want it judged again", details)
		}
	}
	f.deletedBy(t, "judged again")
}

func TestAHoldOfASupersededOriginalByAnOlderCheckIsNoVerdict(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	f.supersede(t, true, withFiveOne)
	for _, c := range []struct {
		check any
		due   bool
	}{{RecordLogic, false}, {nil, true}, {11, true}, {RecordLogic - 1, true}} {
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET supersededhold = 'kept for an admin', supersededholdfor = $2,
			supersededholdcheck = $3::integer WHERE id = $1`, rtSource, rtNewVersion, c.check)
		ids, err := f.r.supersededDue(ctx, f.settings(t), time.Now(), 10)
		if err != nil || (len(ids) == 1) != c.due {
			t.Errorf("one held by check %v: due %v, %v; want due %v", c.check, ids, err, c.due)
		}
	}
}

// A hold says which check wrote it, so that it is no verdict of the next.
func TestAHoldSaysWhichCheckWroteIt(t *testing.T) {
	t.Run("a title's", func(t *testing.T) {
		f, _ := newWholeFixture(t, twoProgrammes(t))
		f.passKeeping(t)
		got, want := f.step(t, rtFilm), " details="+HeldDetails(rtVersion)
		if !strings.HasSuffix(got, want) || !strings.HasSuffix(want, ", check 18") {
			t.Errorf("the retire step: %s; want it to end %q", got, want)
		}
		if !strings.Contains(got, "more than one programme") {
			t.Errorf("the retire step: %s; want it held for its programmes", got)
		}
	})
	t.Run("a superseded original's", func(t *testing.T) {
		f := newRetireFixture(t)
		f.supersede(t, true, stereo)
		f.set(t, SettingSupersededAccept, "losslessAudio")
		f.passKeeping(t)
		if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE id = $1 AND supersededhold IS NOT NULL
			AND supersededholdcheck = $2`, rtSource, RecordLogic); n != 1 {
			t.Error("the superseded original's hold doesn't say its check")
		}
	})
}

// twoProgrammes makes the probe of a whole title say what the contract's check
// alone keeps an original for: two programmes in the file.
func twoProgrammes(t *testing.T) func(w *wholeTitle) {
	return func(w *wholeTitle) { obj(t, w.Probe, "format")["nb_programs"] = json.Number("2") }
}

// losslessSound makes the sound of a whole title lossless, which its package
// doesn't carry and the master spec drops by design.
func losslessSound(t *testing.T) func(w *wholeTitle) {
	return func(w *wholeTitle) {
		obj(t, w.Probe, "streams", 1)["codec_name"] = "flac"
		sound := obj(t, w.Source, "streams", 1)
		sound["codec"], sound["lossless"] = "flac", true
		obj(t, w.Source, "essence")["losslessAudio"] = true
	}
}

// recordedBefore claims the fixture's original and records its deletion as
// accepting accepted, as a check before this one did, and stops there.
func (f *retireFixture) recordedBefore(t *testing.T, accepted ...string) {
	t.Helper()
	rt := f.claimed(t)
	reason := RetireReason
	if _, err := WriteEvent(f.itemDir, Event{ID: *rt.src.RetireEventID, At: *rt.src.RetireEventAt, By: RetiredBy,
		Kind: EventOriginalDeleted, VersionID: rtVersion, SourceID: rtSource, Reason: &reason, Accepted: append([]string{}, accepted...)}); err != nil {
		t.Fatal(err)
	}
}

// An event recorded by an older check whose file is there still is asked of
// this one: where it keeps the original, or names other losses than the event
// accepts, the event is taken back, and the original stays.
func TestADeletionRecordedByAnOlderCheckIsAskedAgain(t *testing.T) {
	for _, c := range []struct {
		name     string
		change   func(w *wholeTitle)
		accepted []string
		want     string // why it is kept, "": it goes
	}{
		{"nothing lost, nothing accepted", nil, []string{}, ""},
		{"what is lost accepted", losslessSound(t), []string{"losslessAudio"}, ""},
		{"kept by this check", twoProgrammes(t), []string{}, "more than one programme"},
		{"a loss it doesn't accept", losslessSound(t), []string{}, "accepted by its event: nothing; not in the package: lossless audio"},
		{"a loss that is none", nil, []string{"losslessAudio"}, "accepted by its event: lossless audio; not in the package: nothing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := newWholeFixture(t, c.change)
			f.recordedBefore(t, c.accepted...)
			rep := f.passKeeping(t)
			s := f.source(t, rtSource)
			if c.want == "" {
				if rep.Originals != 1 || s.State != SourceDeleted {
					t.Errorf("the pass: %+v; the source %s, %s; want it deleted", rep, s.State, deref(s.Error))
				}
				return
			}
			if rep.Originals != 0 {
				t.Errorf("the pass deleted it: %+v", rep)
			}
			f.kept(t)
			if !strings.Contains(deref(s.Error), c.want) {
				t.Errorf("kept for %q; want %q", deref(s.Error), c.want)
			}
		})
	}
}

// wholeMaster gives the fixture's movie another file, whose version, of a whole
// package too, is complete, as supersede does.
func (f *retireFixture) wholeMaster(t *testing.T) {
	t.Helper()
	cur := f.supersede(t, false, nil)
	b, err := os.ReadFile(cur)
	if err != nil {
		t.Fatal(err)
	}
	size, qh1, err := QH1(cur)
	if err != nil {
		t.Fatal(err)
	}
	w := wholeRecords(t, rtNewSource, size, qh1, "sha256:"+SHA256(b))
	w.VersionID = rtNewVersion
	w.Write(t, f.itemDir, rtNewPackage, nil)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2, supersededat = now()
		WHERE id = $1`, rtVersion, rtNewVersion)
	f.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat)
		VALUES ($1, $2, ARRAY[$3::varchar], 'complete', $4, $5, now() - interval '1 hour')`, rtNewVersion, rtFilm, rtNewSource,
		rtNewPackage, VersionDir(f.itemDir, rtNewVersion))
}

// The same of an original another file took the place of: it goes where the
// master carries it and the version made of it lets it go; and its recorded
// event is asked again.
func TestASupersededOriginalIsAskedOfTheContractsCheck(t *testing.T) {
	for _, c := range []struct {
		name     string
		change   func(w *wholeTitle)
		recorded bool
		want     string
	}{
		{"whole", nil, false, ""},
		{"whole, its event recorded", nil, true, ""},
		{"two programmes", twoProgrammes(t), false, "more than one programme"},
		{"two programmes, its event recorded by an older check", twoProgrammes(t), true, "more than one programme"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, _ := newWholeFixture(t, c.change)
			f.wholeMaster(t)
			if c.recorded {
				ctx := context.Background()
				rt := &retirement{src: f.source(t, rtSource), superseded: rtNewSource, itemDir: f.itemDir}
				var err error
				if rt.ver, err = f.r.masterOf(ctx, rt.src); err != nil || rt.ver == nil {
					t.Fatalf("the master: %v", err)
				}
				if ok, err := f.r.claimSuperseded(ctx, f.p, time.Now(), rt); err != nil || !ok {
					t.Fatalf("the claim: %v, %v", ok, err)
				}
				reason := supersededReason(rtNewSource, rtNewVersion)
				if _, err := WriteEvent(f.itemDir, Event{ID: *rt.src.RetireEventID, At: *rt.src.RetireEventAt, By: SupersededRetiredBy,
					Kind: EventOriginalDeleted, VersionID: rtVersion, SourceID: rtSource, Reason: &reason, Accepted: []string{}}); err != nil {
					t.Fatal(err)
				}
			}
			f.passKeeping(t)
			if c.want == "" {
				if s := f.source(t, rtSource); s.State != SourceDeleted || exists(f.original) {
					t.Errorf("the old source: %s, its file there %v; want it deleted", s.State, exists(f.original))
				}
				return
			}
			f.superseded(t, c.name)
			var said string
			if err := f.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(supersededhold, '') || COALESCE(error, '')
				FROM com_nalet_katalog_itemsources WHERE id = $1`, rtSource).Scan(&said); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(said, c.want) {
				t.Errorf("kept for %q; want %q", said, c.want)
			}
		})
	}
}

// The event of a deletion names every loss the check does, and nothing else.
func TestTheEventAcceptsWhatTheCheckNames(t *testing.T) {
	f, _ := newWholeFixture(t, losslessSound(t))
	f.deletedBy(t, "a lossless sound")
	evs := f.originalDeletedEvents(t)
	if len(evs) != 1 {
		t.Fatalf("events: %v", evs)
	}
	if acc, _ := evs[0].Get("accepted"); !slices.Equal(stringsOf(acc), []string{"losslessAudio"}) {
		t.Errorf("accepted: %v", acc)
	}
	if got := f.step(t, rtFilm); !strings.HasSuffix(got, "details=lost: lossless audio") {
		t.Errorf("the retire step: %s", got)
	}
}

// Right before the file goes, on every path that comes to it, the disk is
// asked: another file in its place, a package that lost a segment since it was
// verified, a package shorter than its film.
func TestTheDiskIsAskedRightBeforeADeletion(t *testing.T) {
	f, _ := newWholeFixture(t, nil)
	f.recordedBefore(t)
	if err := os.Remove(f.versionDir + "/hls/v0/seg-00100.m4s"); err != nil {
		t.Fatal(err)
	}
	if rep := f.passKeeping(t); rep.Originals != 0 {
		t.Errorf("the pass: %+v; want it kept: its package lacks a segment", rep)
	}
	f.kept(t)
	if said := deref(f.source(t, rtSource).Error); !strings.HasSuffix(said, " stays: package on the disk: not whole") {
		t.Errorf("kept for %q; want its package on the disk", said)
	}

	// the middle of the file changed, its size, its ends and its time not
	f, _ = newWholeFixture(t, nil)
	f.recordedBefore(t)
	fi, err := os.Stat(f.original)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f.original)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 1
	if err := os.WriteFile(f.original, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(f.original, fi.ModTime(), fi.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, qh1, err := QH1(f.original); err != nil || qh1 != deref(f.source(t, rtSource).QH1) {
		t.Fatalf("its quick hash tells it from the one read: %v", err)
	}
	f.passKeeping(t)
	f.kept(t)
	if said := deref(f.source(t, rtSource).Error); !strings.HasSuffix(said, " stays: original on the disk: not the file that was read") {
		t.Errorf("kept for %q; want its file on the disk", said)
	}
	if got, err := os.ReadFile(f.original); err != nil || !bytes.Equal(got, b) {
		t.Errorf("the file: %v", err)
	}
}

// What a dry run of an older check showed is no review: its run retires nothing
// of it.
func TestADryRunOfAnOlderCheckIsNoReview(t *testing.T) {
	f := newListFixture(t)
	dry, _ := f.dry(t, rtFilm)
	var digest string
	if err := f.st.Pool().QueryRow(context.Background(), `SELECT digest FROM com_nalet_katalog_retirerunitems WHERE run_id = $1`,
		dry.ID).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	// the digest as checks before wrote it, of the losses and the files alone
	accepted, moving := []string{"maxAudioChannels"}, []string{f.de, f.en, f.nfo}
	if digest != reviewDigest(accepted, moving) {
		t.Fatalf("the dry run's digest is not of %v and %v", accepted, moving)
	}
	var old strings.Builder
	for _, part := range [][]string{accepted, moving} {
		slices.Sort(part)
		for _, x := range part {
			old.WriteString(x + "\x00")
		}
		old.WriteString("\x01")
	}
	older := SHA256([]byte(old.String()))
	if older == digest {
		t.Error("the digest doesn't say its check")
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_retirerunitems SET digest = $2 WHERE run_id = $1`, dry.ID, older)
	if _, items := f.retire(t, dry.ID); !strings.HasPrefix(onlySaid(items), "skipped: it changed since the dry run: ") {
		t.Errorf("the run: %s", onlySaid(items))
	}
	f.kept(t)
}

func onlySaid(items []ListItem) string {
	if len(items) != 1 {
		return "not one title"
	}
	return said(items[0])
}
