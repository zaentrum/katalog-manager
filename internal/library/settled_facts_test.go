package library

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/facts/factstest"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// What the bus is told of originals and of the checks of versions (migration
// 089): catalog.original.settled and catalog.version.verified.

const factExtra = "e4e4e4e4-0000-4000-8000-000000000004"

// saidOf sends the facts that wait and answers those that are no step's, the
// fixtures' ids by what they are, sorted.
func saidOf(t *testing.T, st *store.Store) []string {
	t.Helper()
	ids := strings.NewReplacer(rtFilm, "film", rtSource, "old", rtNewSource, "new", rtVersion, "v1", rtNewVersion, "v2", factExtra, "extra")
	out := []string{}
	for _, f := range factstest.Send(t, st) {
		if f.Topic != factstest.StepEnded {
			out = append(out, ids.Replace(f.Settled()))
		}
	}
	slices.Sort(out)
	return out
}

// tells fails unless the facts that wait are want.
func tells(t *testing.T, st *store.Store, when string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := saidOf(t, st); !slices.Equal(got, want) {
		t.Errorf("%s: told %q\nwant %q", when, got, want)
	}
}

// again has the title's retire step, its original and its extras asked anew:
// what a failure or a hold has them wait for is over.
func (f *retireFixture) again(t *testing.T) {
	t.Helper()
	f.execSQL(t, `DELETE FROM com_nalet_katalog_itemprocessingsteps WHERE step = 'retire'`)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET error = NULL, modifiedat = now() - interval '2 days', supersededhold = NULL,
		supersededholdfor = NULL, supersededholdcheck = NULL`)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemextras SET error = NULL, modifiedat = now() - interval '2 days'`)
}

const (
	wholeV1 = "version.verified whole item=film version=v1"
	wholeV2 = "version.verified whole item=film version=v2"
	keptOld = "original.settled kept item=film source=old for="
)

// oneSubtitle is a package of the fixture's film without its German subtitles.
var oneSubtitle = map[string]any{"surround": true, "maxAudioChannels": 6, "audioLanguages": []string{"en"},
	"subtitleLanguages": []string{"en"}}

// Each way an original is deleted, held, let go or kept, and each full check of
// a version, tells its fact, by its schema; rolled back, it tells none.
func TestWhatBecomesOfAnOriginalIsTold(t *testing.T) {
	ctx := context.Background()
	pass := func(t *testing.T, f *retireFixture) { _, _ = f.r.Pass(ctx) }
	lets := func(f *retireFixture) { f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil } }
	decide := func(decision string) func(t *testing.T, f *retireFixture) {
		return func(t *testing.T, f *retireFixture) {
			_, _ = DecideSuperseded(ctx, f.st.Pool(), rtSource, decision, "an-admin")
		}
	}
	superseded := func(pkg map[string]any) func(t *testing.T) *retireFixture {
		return func(t *testing.T) *retireFixture {
			f := newRetireFixture(t)
			f.supersede(t, true, pkg)
			return f
		}
	}
	verifies := func(t *testing.T, f *retireFixture) {
		now := time.Now().UTC().Truncate(time.Second)
		_, _ = verifierOf(f, &now).Pass(ctx)
	}
	for _, c := range []struct {
		name string
		of   func(t *testing.T) *retireFixture
		does func(t *testing.T, f *retireFixture)
		want []string
		// told also where the title's rows roll back: it is no word of theirs
		always bool
	}{
		{name: "deleted after packaging", of: newRetireFixture, does: pass,
			want: []string{wholeV1, "original.settled retired item=film source=old version=v1 by=policy"}},
		{name: "deleted, its place taken", of: superseded(withFiveOne), does: pass,
			want: []string{wholeV2, "original.settled retired item=film source=old version=v2 by=policy"}},
		{name: "an extra's deleted", of: func(t *testing.T) *retireFixture {
			f := newRetireFixtureOf(t, fiveOne, stereo)
			f.pass(t) // the film's own is held
			lets(f)
			anExtra(t, f, factExtra)
			return f
		}, does: pass, want: []string{"original.settled retired extra=extra parent=film by=policy"}},
		{name: "kept for a subtitle language", of: func(t *testing.T) *retireFixture { return newRetireFixtureOf(t, sevenOne, oneSubtitle) },
			does: pass, want: []string{keptOld + "subtitleLanguages:de"}},
		{name: "kept for its surround", of: func(t *testing.T) *retireFixture { return newRetireFixtureOf(t, fiveOne, stereo) },
			does: pass, want: []string{keptOld + "surround"}},
		{name: "kept, its place taken", of: superseded(oneSubtitle), does: pass, want: []string{keptOld + "subtitleLanguages:de"}},
		{name: "kept, its place taken, its captions not known", of: func(t *testing.T) *retireFixture {
			f := superseded(withFiveOne)(t)
			f.execSQL(t, `DELETE FROM com_nalet_katalog_sourcecaptions`)
			return f
		}, does: pass, want: []string{keptOld + "closedCaptionsUnknown"}},
		{name: "kept for the version made of it", of: func(t *testing.T) *retireFixture {
			f := superseded(withFiveOne)(t)
			f.madeOfIt(t, packageRecord(oneSubtitle))
			return f
		}, does: pass, want: []string{keptOld + "subtitleLanguages:de"}},
		{name: "kept, no record of it", of: func(t *testing.T) *retireFixture {
			f := superseded(withFiveOne)(t)
			if err := os.RemoveAll(f.sourceDir); err != nil {
				t.Fatal(err)
			}
			return f
		}, does: pass, want: []string{keptOld + "noRecord"}},
		{name: "an extra's kept", of: func(t *testing.T) *retireFixture {
			f := newRetireFixtureOf(t, fiveOne, stereo)
			f.pass(t)
			anExtra(t, f, factExtra)
			return f
		}, does: pass, want: []string{"original.settled kept extra=extra parent=film for=noRecord"}},
		{name: "an admin keeps a superseded one", of: superseded(oneSubtitle), does: decide(DecisionKeep),
			want: []string{"original.settled held item=film source=old by=admin"}},
		{name: "an admin accepts one they kept", of: func(t *testing.T) *retireFixture {
			f := superseded(oneSubtitle)(t)
			decide(DecisionKeep)(t, f)
			return f
		}, does: decide(DecisionAccept), want: []string{"original.settled released item=film source=old by=admin"}},
		{name: "an admin accepts one nobody kept", of: superseded(oneSubtitle), does: decide(DecisionAccept), want: nil},
		{name: "a new version whole", of: newRetireFixture, does: verifies, want: []string{wholeV1}},
		{name: "a new version, a file changed", of: func(t *testing.T) *retireFixture {
			f := newRetireFixture(t)
			librarytest.Write(t, filepath.Join(f.versionDir, "hls/v0/seg0.m4s"), []byte("a segment of the pictur3"))
			return f
		}, does: verifies, want: []string{"version.verified broken item=film version=v1"}, always: true},
		{name: "a new version, a file too many", of: func(t *testing.T) *retireFixture {
			f := newRetireFixture(t)
			librarytest.Write(t, filepath.Join(f.versionDir, "hls/v0/seg9.m4s"), []byte("one more"))
			return f
		}, does: verifies, want: []string{"version.verified broken item=film version=v1"}, always: true},
		{name: "a file missing before a deletion", of: func(t *testing.T) *retireFixture {
			f := newRetireFixture(t)
			if err := os.Remove(filepath.Join(f.versionDir, "hls/a0/seg0.m4s")); err != nil {
				t.Fatal(err)
			}
			return f
		}, does: pass, want: []string{"version.verified broken item=film version=v1"}, always: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := c.of(t)
			factstest.On(t, f.st)
			f.execSQL(t, `DELETE FROM com_nalet_katalog_facts`)
			undo := factstest.RollBack(t, f.st)
			c.does(t, f)
			undo()
			if got := saidOf(t, f.st); !c.always && len(got) > 0 {
				t.Errorf("rolled back, it told %q", got)
			}
			f.again(t)
			c.does(t, f)
			tells(t, f.st, c.name, c.want...)
		})
	}
}

// An admin's list tells what it deletes as the admin's, and why the gate keeps
// one it was to delete; a dry run, which only shows, tells nothing.
func TestAListTellsWhatItDoesAndADryRunNothing(t *testing.T) {
	t.Run("deleted", func(t *testing.T) {
		f := newListFixture(t)
		factstest.On(t, f.st)
		dry, _ := f.dry(t, rtFilm)
		tells(t, f.st, "a dry run of one it would delete")
		undo := factstest.RollBack(t, f.st)
		if _, items := f.retire(t, dry.ID); deref(items[0].Result) == ListRetired {
			t.Fatalf("rolled back: %s", said(items[0]))
		}
		undo()
		tells(t, f.st, "rolled back")
		f.again(t)
		dry, _ = f.dry(t, rtFilm)
		if _, items := f.retire(t, dry.ID); deref(items[0].Result) != ListRetired {
			t.Fatalf("the list: %s", said(items[0]))
		}
		tells(t, f.st, "the list", "original.settled retired item=film source=old version=v1 by=admin")
	})
	t.Run("a dry run of one it keeps", func(t *testing.T) {
		f := listFixtureOf(t, newRetireFixtureOf(t, sevenOne, oneSubtitle))
		factstest.On(t, f.st)
		if _, items := f.dry(t, rtFilm); deref(items[0].Result) != ListSkipped {
			t.Fatalf("the dry run: %s", said(items[0]))
		}
		tells(t, f.st, "a dry run of one it keeps")
	})
	for _, at := range []int{1, 2} {
		t.Run(fmt.Sprintf("kept at the check %d", at), func(t *testing.T) {
			f := newListFixture(t)
			factstest.On(t, f.st)
			dry, _ := f.dry(t, rtFilm)
			calls := 0
			f.gate.turn = func(string) (string, bool) {
				if calls++; calls == at {
					f.rewritePackage(t, func(pkg map[string]any) {
						for k, v := range packageRecord(oneSubtitle) {
							pkg[k] = v
						}
					}, nil)
				}
				return "", false
			}
			if _, items := f.retire(t, dry.ID); deref(items[0].Result) != ListSkipped {
				t.Fatalf("the list: %s", said(items[0]))
			}
			f.kept(t)
			tells(t, f.st, "the list", keptOld+"subtitleLanguages:de")
		})
	}
}

// Why an original is kept is told once: the same again is told no more, another
// is; and one that was let go meanwhile, or is another file, is told again. A
// file in another place is the same file.
func TestWhyAnOriginalIsKeptIsToldOnceForEachChange(t *testing.T) {
	f := newRetireFixtureOf(t, sevenOne, oneSubtitle)
	factstest.On(t, f.st)
	pass := func(when string, want ...string) {
		t.Helper()
		f.again(t)
		f.pass(t)
		tells(t, f.st, when, want...)
	}
	german, both := keptOld+"subtitleLanguages:de", keptOld+"subtitleLanguages:de,subtitleLanguages:en"
	pass("kept", german)
	pass("kept for the same")
	none := map[string]any{"surround": true, "maxAudioChannels": 6, "audioLanguages": []string{"en"}, "subtitleLanguages": []string{}}
	f.madeOfIt(t, packageRecord(none))
	pass("kept for another language too", both)
	f.madeOfIt(t, packageRecord(oneSubtitle))
	pass("kept for the first again", german)

	// the gate lets it go, and a file beside it that is another keeps it there
	f.madeOfIt(t, packageRecord(withFiveOne))
	good, err := os.ReadFile(f.original)
	if err != nil {
		t.Fatal(err)
	}
	librarytest.Write(t, f.original, []byte("another file"))
	f.again(t)
	if rep := f.passKeeping(t); rep.Originals != 0 {
		t.Fatalf("a file that is not the one recorded: %+v", rep)
	}
	saidOf(t, f.st)
	librarytest.Write(t, f.original, good)
	f.madeOfIt(t, packageRecord(oneSubtitle))
	pass("let go, then kept for the same", german)

	// where it lies is none of it, what it is is; its captions were read of the
	// file it was
	unread := keptOld + "closedCaptionsUnknown,subtitleLanguages:de"
	was := *f.source(t, rtSource).QH1
	for _, c := range []struct {
		name, change string
		want         []string
	}{
		{"in another place", `librarypath = 'elsewhere/film.mkv', filename = 'film.mkv'`, nil},
		{"hashed as it was", `qh1 = qh1, sizebytes = sizebytes`, nil},
		{"its hash not known, its size the same", `qh1 = NULL`, nil},
		{"its hash known again", `qh1 = '` + was + `'`, nil},
		{"another hash", `qh1 = 'sha256:' || repeat('2', 64)`, []string{unread}},
		{"another hash again, for the same", `qh1 = 'sha256:' || repeat('3', 64)`, []string{unread}},
		{"the same hash, another size", `sizebytes = 5`, nil},
	} {
		f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET `+c.change)
		pass(c.name, c.want...)
	}
}

// Of an extra's original, asked in every pass, the same is told once too, also
// by two instances at one time, and let go and kept again it is told again.
func TestWhyAnExtrasOriginalIsKeptIsToldOnce(t *testing.T) {
	f := newRetireFixtureOf(t, fiveOne, stereo)
	f.pass(t)
	anExtra(t, f, factExtra)
	factstest.On(t, f.st)
	const kept = "original.settled kept extra=extra parent=film for="
	f.pass(t)
	tells(t, f.st, "kept", kept+"noRecord")
	f.pass(t)
	tells(t, f.st, "kept again")
	f.r.extraGate = func(string) (Gate, error) { return Gate{Lost: []string{"hdr"}}, nil }
	f.pass(t)
	tells(t, f.st, "kept for another reason", kept+"hdr")
	f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
	src := filepath.Join(f.p.Extras, "example-film-"+factExtra[:2], "Trailer.mkv")
	was, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	librarytest.Write(t, src, []byte("another file"))
	if _, err := f.r.Pass(context.Background()); err == nil {
		t.Fatal("an extra's file that is another is no error")
	}
	librarytest.Write(t, src, was)
	f.again(t)
	f.r.extraGate = ExtraGate
	f.pass(t)
	tells(t, f.st, "let go, then kept", kept+"noRecord")

	// an extra whose record leaves the library has nothing told of it
	const told = `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE keptfor IS NOT NULL`
	f.execSQL(t, `UPDATE com_nalet_katalog_itemextras SET recordpath = 'recorded'`)
	f.execSQL(t, `UPDATE com_nalet_katalog_itemextras SET recordpath = NULL`)
	if n := countOf(t, f, told); n != 0 {
		t.Errorf("an extra whose record left is noted as told: %d", n)
	}

	// two at once, neither knowing of the other
	f.execSQL(t, `UPDATE com_nalet_katalog_itemextras SET keptfor = NULL`)
	hold := storetest.OneConn(t, f.st)
	tx, err := hold.Pool().Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), `SELECT 1 FROM com_nalet_katalog_itemextras FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	var both sync.WaitGroup
	for _, r := range []*Retirer{f.r, f.another(t)} {
		both.Add(1)
		go func() {
			defer both.Done()
			r.tellKeptExtras(context.Background(), map[string]keptTogether{"noRecord": {[]string{keptNoRecord}, []string{factExtra}}})
		}()
	}
	waits := func() int {
		return storetest.Count(t, f.st, `SELECT count(*) FROM pg_stat_activity WHERE cardinality(pg_blocking_pids(pid)) > 0
			AND datname = current_database() AND query LIKE '%keptfor%'`)
	}
	for end := time.Now().Add(20 * time.Second); waits() < 2; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the two do not wait for the row")
		}
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	both.Wait()
	tells(t, f.st, "two at one time", kept+"noRecord")
}

// A server of an older release on this database goes on, with its own
// statements: what it deletes, checks and decides is told, what it keeps is
// not, as it says no codes, and what this one told last stays.
func TestAnOlderServersStatementsGoOn(t *testing.T) {
	f := newRetireFixtureOf(t, sevenOne, oneSubtitle)
	factstest.On(t, f.st)
	f.pass(t)
	tells(t, f.st, "kept by this one", keptOld+"subtitleLanguages:de")
	for _, c := range []struct {
		name, sql string
		want      []string
	}{
		{"kept", `UPDATE com_nalet_katalog_itemsources SET state = 'present', retireeventid = NULL, retireeventat = NULL, trashpath = NULL,
			error = 'not in the package: subtitles (de)', modifiedat = now() WHERE state IN ('present', 'retiring')`, nil},
		{"held", `UPDATE com_nalet_katalog_items SET retirehold = true`, nil},
		{"checked by its chain", `UPDATE com_nalet_katalog_itemversions SET verifiedat = now(), verifiedlevel = 'chain'`, nil},
		{"checked in full", `UPDATE com_nalet_katalog_itemversions SET verifiedat = now() + interval '1 second', verifiedlevel = 'full'`,
			[]string{wholeV1}},
		// what no retirement claimed is none
		{"marked deleted", `UPDATE com_nalet_katalog_itemsources SET state = 'deleted'`, nil},
		{"marked present", `UPDATE com_nalet_katalog_itemsources SET state = 'present'`, nil},
		// a version that stands for nothing, first of the title's by its id
		{"another version", `INSERT INTO com_nalet_katalog_itemversions (id, item_id, state)
			SELECT '00000000-0000-4000-8000-000000000000', item_id, 'superseded' FROM com_nalet_katalog_itemversions`, nil},
		{"claimed", `UPDATE com_nalet_katalog_itemsources SET state = 'retiring', retireeventid = 'ev-1', retireeventat = now()`, nil},
		{"deleted", `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', deletedat = now(), deletedby = '` + RetiredBy + `',
			arrivalpath = NULL WHERE retireeventid = 'ev-1' AND state = 'retiring'`,
			[]string{"original.settled retired item=film source=old version=v1 by=policy"}},
	} {
		f.execSQL(t, c.sql)
		tells(t, f.st, c.name, c.want...)
	}
}

// A title taken over into the library, and its revert, tell nothing of its
// originals nor of its versions: they take over what is there.
func TestATitleTakenOverAndBackTellsNothing(t *testing.T) {
	f := newMigrationFixture(t)
	factstest.On(t, f.st)
	f.adopts(t, mgGone)
	tells(t, f.st, "taken over, its original gone")
	f.retired(t) // taken over, then its original and its extra's deleted
	if got := saidOf(t, f.st); len(got) != 3 || !strings.HasPrefix(got[0], "original.settled retired extra=") ||
		!strings.HasPrefix(got[1], "original.settled retired item=") || !strings.HasPrefix(got[2], "version.verified whole ") {
		t.Errorf("told %q; want the two deleted and the check before it", got)
	}
	if state, why := f.reverts(t, mgFilm); state != StateReverted || why != "" {
		t.Fatalf("the revert: %s %s", state, why)
	}
	tells(t, f.st, "reverted")
}

// Where the fact of a deletion can't be written the deletion goes on, and the
// log says it, once however many there are: undone, it would put a file back
// that is deleted. A fact of an original kept stays away with its row.
func TestADeletionGoesOnWithoutItsFact(t *testing.T) {
	refuse := `ALTER TABLE com_nalet_katalog_facts ADD CONSTRAINT zz_none CHECK (topic <> 'catalog.original.settled')`
	f := newRetireFixture(t)
	f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
	anExtra(t, f, factExtra)
	factstest.On(t, f.st)
	f.execSQL(t, refuse)
	said := logged(t)
	if rep := f.pass(t); rep.Originals != 1 || rep.Extras != 1 {
		t.Fatalf("the pass: %+v", rep)
	}
	if s := f.source(t, rtSource); s.State != SourceDeleted {
		t.Errorf("the original is %s", s.State)
	}
	if lines := said.lines("catalog facts: that the original"); len(lines) != 1 {
		t.Errorf("two facts left out are logged %d times, want once: %q", len(lines), lines)
	}
	tells(t, f.st, "the check alone is told", wholeV1)

	g := newRetireFixtureOf(t, sevenOne, oneSubtitle)
	factstest.On(t, g.st)
	g.execSQL(t, refuse)
	if _, err := g.r.Pass(context.Background()); err == nil {
		t.Error("a hold whose fact can't be written is no error")
	}
	if n := countOf(t, g, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE keptfor IS NOT NULL`); n != 0 {
		t.Error("it is noted as told")
	}
	g.kept(t)
}

// What a check could not read is no finding of the version: a storage away, a
// read that failed. A version replaced meanwhile isn't told of either.
func TestACheckThatCouldNotBeMadeTellsNothing(t *testing.T) {
	f := newRetireFixture(t)
	factstest.On(t, f.st)
	ctx := context.Background()
	broken := &Broken{File: filepath.Join(f.versionDir, "hls/v0/seg0.m4s"), Reason: "its hash is another"}
	now := time.Now()
	for _, c := range []struct {
		name         string
		ctx          context.Context
		id, dir, pkg string
		err          error
		want         []string
	}{
		{"broken", ctx, rtVersion, f.versionDir, rtPackage, broken, []string{"version.verified broken item=film version=v1"}},
		{"no error", ctx, rtVersion, f.versionDir, rtPackage, nil, nil},
		{"a read that failed", ctx, rtVersion, f.versionDir, rtPackage, &Broken{File: broken.File, Reason: "it can't be read", Cause: os.ErrPermission}, nil},
		{"another error", ctx, rtVersion, f.versionDir, rtPackage, os.ErrDeadlineExceeded, nil},
		{"another package by now", ctx, rtVersion, f.versionDir, rtNewPackage, broken, nil},
		{"another folder by now", ctx, rtVersion, f.versionDir + "x", rtPackage, broken, nil},
		{"no such version", ctx, rtNewVersion, f.versionDir, rtPackage, broken, nil},
	} {
		KeepCheck(c.ctx, f.st.Pool(), f.p, c.id, c.dir, c.pkg, now, time.Now(), c.err)
		tells(t, f.st, c.name, c.want...)
	}
	over, stop := context.WithCancel(ctx)
	stop()
	KeepCheck(over, f.st.Pool(), f.p, rtVersion, f.versionDir, rtPackage, now, time.Now(), broken)
	tells(t, f.st, "the service stops")
	f.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded'`)
	KeepCheck(ctx, f.st.Pool(), f.p, rtVersion, f.versionDir, rtPackage, now, time.Now(), broken)
	tells(t, f.st, "superseded by now")
}

// A volume that is away makes no version broken, also where the catalog has one
// storage, whose mark says nothing: the empty folder it leaves, or nothing at
// all, holds neither movies/ nor series/, and one that came back before the
// answer has the file the check missed. A version whose folder is gone is told,
// also where its title has no other one.
func TestAVolumeThatIsAwayMakesNoVersionBroken(t *testing.T) {
	ctx := context.Background()
	unmount := func(t *testing.T, root string) (back func()) {
		away := root + "-unmounted"
		if err := os.Rename(root, away); err != nil {
			t.Fatal(err)
		}
		return func() {
			if err := os.RemoveAll(root); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(away, root); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name  string
		check func(t *testing.T, f *retireFixture, check func() (*Chain, error)) (*Chain, error)
		want  []string
	}{
		{"away, an empty mount point left", func(t *testing.T, f *retireFixture, check func() (*Chain, error)) (*Chain, error) {
			unmount(t, f.p.Root)
			if err := os.Mkdir(f.p.Root, 0o755); err != nil {
				t.Fatal(err)
			}
			return check()
		}, nil},
		{"away, nothing left", func(t *testing.T, f *retireFixture, check func() (*Chain, error)) (*Chain, error) {
			unmount(t, f.p.Root)
			return check()
		}, nil},
		{"back before the answer", func(t *testing.T, f *retireFixture, check func() (*Chain, error)) (*Chain, error) {
			defer unmount(t, f.p.Root)()
			return check()
		}, nil},
		{"its folder gone", func(t *testing.T, f *retireFixture, check func() (*Chain, error)) (*Chain, error) {
			if err := os.RemoveAll(f.versionDir); err != nil {
				t.Fatal(err)
			}
			return check()
		}, []string{"version.verified broken item=film version=v1"}},
	} {
		for _, by := range []string{"the verifier", "the retire job"} {
			t.Run(c.name+"/"+by, func(t *testing.T) {
				f := newRetireFixture(t)
				factstest.On(t, f.st)
				checked := 0
				read := func(ctx context.Context, dir string, full bool) (*Chain, error) {
					checked++
					return c.check(t, f, func() (*Chain, error) { return VerifyVersionContext(ctx, dir, full) })
				}
				if by == "the verifier" {
					now := time.Now().UTC().Truncate(time.Second)
					v := verifierOf(f, &now)
					v.read = read
					_, _ = v.Pass(ctx)
				} else {
					was := verifyVersion
					t.Cleanup(func() { verifyVersion = was })
					verifyVersion = read
					_, _ = f.r.Pass(ctx)
				}
				if checked != 1 {
					t.Fatalf("checked %d times", checked)
				}
				tells(t, f.st, c.name, c.want...)
			})
		}
	}
}

// A storage that is away by its mark makes no version broken, whatever lies
// where it was, another's library too.
func TestAStorageThatIsAwayMakesNoVersionBroken(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(root string) (back func())) {
		factstest.On(t, s.st)
		file := filepath.Join(s.version, "hls/v0/seg9.m4s")
		gone := &Broken{File: file, Reason: "it is gone", Cause: os.ErrNotExist}
		changed := &Broken{File: file, Reason: "its hash is another"}
		tell := func(since time.Time, broken *Broken) {
			KeepCheck(context.Background(), s.st.Pool(), s.fast, ltVersion, s.version, ltPackage, since, time.Now(), broken)
		}
		before := time.Now()
		back := take(s.two.Fast)
		tell(time.Now(), gone)
		tell(time.Now(), changed)
		back()
		// Nor does a check begun before the storage went, though it is there
		// again by now: its mark alone remembers that.
		tell(before, changed)
		tells(t, s.st, "away")
		tell(time.Now(), gone)
		if got := saidOf(t, s.st); len(got) != 1 || !strings.HasPrefix(got[0], "version.verified broken ") {
			t.Errorf("there again, told %q", got)
		}
	})
}

// What the read right before a deletion finds of the package is told.
func TestWhatTheLastReadFindsBrokenIsTold(t *testing.T) {
	f := newRetireFixture(t)
	factstest.On(t, f.st)
	disk := askDisk
	t.Cleanup(func() { askDisk = disk })
	askDisk = func(_ context.Context, original, _, folder string, _ Doc) diskProblems {
		fi, _ := os.Lstat(original)
		b := &Broken{File: filepath.Join(folder, "hls/v0/seg0.m4s"), Reason: "its hash is another"}
		return diskProblems{seen: fi, pkg: []string{b.Error()}, chain: b}
	}
	_, _ = f.r.Pass(context.Background())
	f.kept(t)
	tells(t, f.st, "the last read", wholeV1, "version.verified broken item=film version=v1")
}

// Why the gate keeps an original when it is asked last, right before the file
// goes, is told too.
func TestWhyTheLastQuestionKeepsAnOriginalIsTold(t *testing.T) {
	f := newRetireFixtureOf(t, sevenOne, withFiveOne)
	factstest.On(t, f.st)
	was := recording
	t.Cleanup(func() { recording = was })
	recording = func() {
		recording = was
		f.madeOfIt(t, packageRecord(oneSubtitle))
	}
	_, _ = f.r.Pass(context.Background())
	f.kept(t)
	tells(t, f.st, "the last question", wholeV1, keptOld+"subtitleLanguages:de")
}

// An accept says released, so what the gate answers next is told, also where it
// keeps the original for the same as before; and of a superseded one it lets go
// nothing stays noted.
func TestWhatTheGateSaysAfterAnAcceptIsTold(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	f.supersede(t, true, oneSubtitle)
	factstest.On(t, f.st)
	pass := func(when string, want ...string) {
		t.Helper()
		f.again(t)
		_, _ = f.r.Pass(ctx)
		tells(t, f.st, when, want...)
	}
	decide := func(decision string, want ...string) {
		t.Helper()
		if _, err := DecideSuperseded(ctx, f.st.Pool(), rtSource, decision, "an-admin"); err != nil {
			t.Fatal(err)
		}
		tells(t, f.st, decision, want...)
	}
	const held, released = "original.settled held item=film source=old by=admin", "original.settled released item=film source=old by=admin"
	kept := keptOld + "subtitleLanguages:de"

	pass("the gate keeps it", kept)
	decide(DecisionKeep, held)
	pass("kept by an admin")
	decide(DecisionAccept, released)
	pass("accepted, and kept all the same", kept)
	decide(DecisionAccept)
	pass("accepted once more", kept)
	pass("kept for the same")

	librarytest.WriteVersion(t, VersionDir(f.itemDir, rtNewVersion), librarytest.Version{VersionID: rtNewVersion, PackageID: rtNewPackage,
		SourceIDs: []string{rtNewSource}, CreatedAt: "2026-11-04T10:00:00Z", Package: packageRecord(withFiveOne)})
	pass("let go", wholeV2, "original.settled retired item=film source=old version=v2 by=policy")
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE keptfor IS NOT NULL`); n != 0 {
		t.Errorf("of one the gate let go, %d stay noted as told", n)
	}
}

// What the gate said stays said where something that is not the gate's answer
// keeps the original next: a failure, or a hold, which say no codes.
func TestWhatWasToldStaysWhereSomethingElseKeepsAnOriginal(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixtureOf(t, sevenOne, oneSubtitle)
	factstest.On(t, f.st)
	const noted = `SELECT count(*) FROM com_nalet_katalog_itemsources WHERE keptfor IS NOT NULL`
	f.pass(t)
	tells(t, f.st, "kept", keptOld+"subtitleLanguages:de")

	librarytest.Write(t, filepath.Join(f.versionDir, PackageFile), []byte("no record"))
	f.again(t)
	_, _ = f.r.Pass(ctx)
	if step := f.step(t, rtFilm); !strings.Contains(step, "cannot be read") || countOf(t, f, noted) != 1 {
		t.Errorf("after a failure: the step %s, %d noted as told", step, countOf(t, f, noted))
	}
	none := &retirement{src: f.source(t, rtSource), itemDir: f.itemDir, ver: &Version{ID: rtVersion}}
	if err := f.r.hold(ctx, none, SurroundHeld); err != nil {
		t.Fatal(err)
	}
	if n := countOf(t, f, noted); n != 1 {
		t.Errorf("after a hold that says no codes: %d noted as told", n)
	}
	f.madeOfIt(t, packageRecord(oneSubtitle))
	f.again(t)
	f.pass(t)
	tells(t, f.st, "kept for the same after both")
}

// A full check is noted, and the deletion it lets go goes on, where that it was
// found whole can't be told.
func TestACheckIsNotedWithoutItsFact(t *testing.T) {
	f := newRetireFixture(t)
	factstest.On(t, f.st)
	f.execSQL(t, `ALTER TABLE com_nalet_katalog_facts ADD CONSTRAINT zz_none CHECK (topic <> 'catalog.version.verified')`)
	said := logged(t)
	if rep := f.pass(t); rep.Originals != 1 {
		t.Fatalf("the pass: %+v", rep)
	}
	if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemversions WHERE verifiedlevel = 'full'`); n != 1 {
		t.Errorf("%d versions noted as checked", n)
	}
	if lines := said.lines("catalog facts: that the version"); len(lines) != 1 || !strings.Contains(lines[0], rtVersion) {
		t.Errorf("the fact left out is logged: %q", lines)
	}
	tells(t, f.st, "the deletion alone", "original.settled retired item=film source=old version=v1 by=policy")
}

// The three facts that may be left out wait 2 seconds at most for their table,
// which another holds: what they tell is written without them.
func TestAFactThatMayBeLeftOutWaitsNotLongForItsTable(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	factstest.On(t, f.st)
	job, err := f.st.StartScanJob(ctx, "nfs", "host/a")
	if err != nil {
		t.Fatal(err)
	}
	f.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'retiring', retireeventid = 'ev-1', retireeventat = now()
		WHERE id = $1`, rtSource)
	tx, err := storetest.OneConn(t, f.st).Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `LOCK TABLE com_nalet_katalog_facts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, sql, id string }{
		{"an original deleted", `UPDATE com_nalet_katalog_itemsources SET state = 'deleted', deletedat = now(), arrivalpath = NULL
			WHERE id = $1`, rtSource},
		{"a version found whole", `UPDATE com_nalet_katalog_itemversions SET verifiedat = now(), verifiedlevel = 'full' WHERE id = $1`,
			rtVersion},
		{"a scan's end", `UPDATE com_nalet_katalog_scanjobs SET status = 'done' WHERE id = $1`, job.ID},
	} {
		within, done := context.WithTimeout(ctx, 10*time.Second)
		began := time.Now()
		tag, err := f.st.Pool().Exec(within, c.sql, c.id)
		done()
		if waited := time.Since(began); err != nil || tag.RowsAffected() != 1 || waited < time.Second {
			t.Errorf("%s: %d rows after %s, %v; want it written once the fact is given up", c.name, tag.RowsAffected(), waited, err)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	tells(t, f.st, "the facts are lost")
}

// The library's part of the examples facts/v1 gives, made by the service.
func TestTheExamplesOfOriginalsAreMadeByTheService(t *testing.T) {
	one := func(t *testing.T, f *retireFixture, topic string) factstest.Fact {
		t.Helper()
		sent := factstest.Of(topic, factstest.Send(t, f.st))
		if len(sent) != 1 {
			t.Fatalf("the facts of %s: %+v, want one", topic, sent)
		}
		return sent[0]
	}
	t.Run("deleted", func(t *testing.T) {
		f := newRetireFixture(t)
		factstest.On(t, f.st)
		f.pass(t)
		all := factstest.Send(t, f.st)
		factstest.Same(t, "catalog.original.settled.json", factstest.Of(factstest.OriginalSettled, all)[0])
		factstest.Same(t, "catalog.version.verified.json", factstest.Of(factstest.VersionVerified, all)[0])
	})
	t.Run("kept", func(t *testing.T) {
		f := newRetireFixtureOf(t, sevenOne, oneSubtitle)
		factstest.On(t, f.st)
		f.pass(t)
		factstest.Same(t, "catalog.original.settled.kept.json", one(t, f, factstest.OriginalSettled))
	})
	t.Run("an extra's kept", func(t *testing.T) {
		f := newRetireFixtureOf(t, fiveOne, stereo)
		f.pass(t)
		anExtra(t, f, factExtra)
		factstest.On(t, f.st)
		f.pass(t)
		factstest.Same(t, "catalog.original.settled.extra.json", one(t, f, factstest.OriginalSettled))
	})
}

// Two holds of one original at a time tell it once.
func TestTwoRunsThatKeepAnOriginalTellItOnce(t *testing.T) {
	f := newRetireFixtureOf(t, sevenOne, oneSubtitle)
	factstest.On(t, f.st)
	ctx := context.Background()
	note := `UPDATE com_nalet_katalog_itemsources SET keptfor = $2 WHERE id = $1`
	codes := []string{"subtitleLanguages:de"}
	first, err := storetest.OneConn(t, f.st).Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(ctx) }()
	if _, err := first.Exec(ctx, note, rtSource, codes); err != nil {
		t.Fatal(err)
	}
	second := make(chan error, 1)
	go func() {
		second <- pgx.BeginFunc(ctx, f.st.Pool(), func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, note, rtSource, codes)
			return err
		})
	}()
	blockedBy(t, f.st, first)
	if err := first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	tells(t, f.st, "two at one time", keptOld+"subtitleLanguages:de")
}
