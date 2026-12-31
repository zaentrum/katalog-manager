package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storage/storagetest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// The rows of the specification's table “A storage that is away” that are the
// library's own (change L.C23): each with a storage missing, empty, another
// volume in its place, and without an answer.

// stored is the retire job's fixture with a second storage, which keeps another
// film with its original and its package.
type stored struct {
	*retireFixture
	two  *storagetest.Two
	fast Paths
	// kept is the film's original there, and version its package.
	kept, version string
}

func newStored(t *testing.T) *stored {
	t.Helper()
	f := newRetireFixture(t)
	f.addMovie(t, ltFilm, ltSource, ltVersion, ltPackage, "Another Film")
	return storedOf(t, f)
}

func storedOf(t *testing.T, f *retireFixture) *stored {
	t.Helper()
	s := &stored{retireFixture: f, two: storagetest.New(t, f.st, &f.cfg, filepath.Join(t.TempDir(), "fast"))}
	f.p = PathsOf(f.cfg)
	arrived := filepath.Join(f.p.Arrivals, "Another Film (2020)")
	s.two.KeepOnFast(t, f.st, ltFilm, f.p.MovieDir(ltFilm), arrived)
	s.fast = f.p.On(s.two.Set.Named("fast"))
	s.kept = s.two.OnFast(filepath.Join(arrived, "Another Film.mkv"))
	s.version = s.two.OnFast(VersionDir(f.p.MovieDir(ltFilm), ltVersion))
	f.r = NewRetirer(f.st.Pool(), f.cfg, processing.New(f.st.Pool()))
	return s
}

// eachAway runs do for each way a storage is away: take takes one away.
func eachAway(t *testing.T, do func(t *testing.T, s *stored, take func(root string) (back func()))) {
	for _, way := range storagetest.Ways {
		t.Run(way.Name, func(t *testing.T) {
			s := newStored(t)
			s.two.PatientElsewhere()
			do(t, s, func(root string) func() {
				back := way.Take(t, s.two, root)
				return func() {
					back()
					// Asked once, one may still say that a change from before is open.
					storagetest.Answers(s.two.Set, s.two.Media)
					storagetest.Answers(s.two.Set, s.two.Fast)
				}
			})
		})
	}
}

// facts is what the catalog says of the originals and the versions of the title
// id: where they are, how, and when that was noted.
func (s *stored) facts(t *testing.T, id string) string {
	t.Helper()
	var out string
	if err := s.st.Pool().QueryRow(context.Background(), `SELECT
		COALESCE((SELECT string_agg(concat_ws(' ', o.id, o.state, o.arrivalpath, o.trashpath, o.deletedat, o.retireeventid, o.error), '; ' ORDER BY o.id)
			FROM com_nalet_katalog_itemsources o WHERE o.item_id = $1), '') || ' / ' ||
		COALESCE((SELECT string_agg(concat_ws(' ', v.id, v.state, v.dir, v.supersededat, v.verifiedat), '; ' ORDER BY v.id)
			FROM com_nalet_katalog_itemversions v WHERE v.item_id = $1), '')`, id).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out + " / " + s.step(t, id)
}

// Every original on a further storage is kept: the retire job passes over it
// without an attempt, a list says so, and one another file took the place of
// stays too.
func TestL_C23_NoOriginalOnAFurtherStorageIsRetired(t *testing.T) {
	s := newStored(t)
	s.two.PatientElsewhere()
	was, facts := storagetest.Files(t, s.two.Fast), s.facts(t, ltFilm)
	if rep := s.pass(t); rep.Originals != 1 || rep.Failed != 0 || exists(s.original) {
		t.Fatalf("the original on the first storage: %+v", rep)
	}
	l := listFixtureOf(t, s.retireFixture)
	run, items := l.dry(t, ltFilm)
	if run.WouldRetire != 0 || len(items) != 1 || !strings.Contains(said(items[0]), OriginalKept) {
		t.Errorf("a list: %+v %+v", run, items)
	}
	s.execSQL(t, `UPDATE com_nalet_katalog_itemversions SET verifiedat = NULL, verifiedlevel = NULL WHERE item_id = $1`, ltFilm)
	if got := s.facts(t, ltFilm); got != facts {
		t.Errorf("the title there is\n%s\nand was\n%s", got, facts)
	}
	if now := storagetest.Files(t, s.two.Fast); now != was {
		t.Errorf("the storage holds\n%s\nand held\n%s", now, was)
	}
}

func TestL_C23_NoReplacedOriginalOnAFurtherStorageIsRetired(t *testing.T) {
	for _, further := range []bool{false, true} {
		f := newRetireFixture(t)
		cur := f.supersede(t, true, withFiveOne)
		s := storedOf(t, f)
		s.two.PatientElsewhere()
		at := f.original
		if further {
			s.two.KeepOnFast(t, f.st, rtFilm, f.itemDir, f.folder, cur)
			at = s.two.OnFast(at)
		}
		rep := f.passKeeping(t)
		if want := map[bool]int{false: 1}[further]; rep.Superseded != want || exists(at) != further {
			t.Errorf("on a further storage %v: %+v, there %v", further, rep, exists(at))
		}
	}
}

// An extra's original goes as its title's does: never on a further storage, and
// on the first not where that goes away right before the file would.
func TestL_C23_AnExtrasOriginalWaitsForItsStorage(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		s.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
		s.execSQL(t, `UPDATE com_nalet_katalog_itemsources SET state = 'deleted'`)
		const extra = "e3e3e3e3-0000-4000-8000-000000000003"
		src := anExtra(t, s.retireFixture, extra)
		deleted := func() int {
			return countOf(t, s.retireFixture, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE sourcedeletedat IS NOT NULL OR sourcepath IS NULL`)
		}
		s.execSQL(t, `UPDATE com_nalet_katalog_items SET storage_id = $2 WHERE id = $1`, rtFilm, storagetest.FastID)
		if rep := s.pass(t); rep.Extras != 0 || !exists(src) || deleted() != 0 {
			t.Errorf("an extra of a title on a further storage: %+v, there %v", rep, exists(src))
		}
		s.execSQL(t, `UPDATE com_nalet_katalog_items SET storage_id = NULL WHERE id = $1`, rtFilm)
		var back func()
		beforeExtraMove = func() { back, beforeExtraMove = take(s.two.Media), nil }
		t.Cleanup(func() { beforeExtraMove = nil })
		if rep, _ := s.r.Pass(context.Background()); rep.Extras != 0 || back == nil {
			t.Fatalf("the pass the storage left: %+v", rep)
		}
		back()
		if !exists(src) || deleted() != 0 {
			t.Errorf("the extra's original is there %v, and %d are noted as deleted", exists(src), deleted())
		}
		s.r = NewRetirer(s.st.Pool(), s.cfg, s.r.steps) // none of its rests
		s.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
		if rep := s.pass(t); rep.Extras != 1 || exists(src) || deleted() != 1 {
			t.Errorf("the storage is back: %+v, there %v", rep, exists(src))
		}
	})
}

// While the first storage is away nothing of it is retired, tried, failed or
// noted; once it is back the job goes on where it was.
func TestL_C23_NothingIsRetiredWhileItsStorageIsAway(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		was, facts := storagetest.Files(t, s.two.Media), s.facts(t, rtFilm)
		back := take(s.two.Media)
		for range 2 {
			if rep := s.pass(t); rep.Originals+rep.Failed+rep.Held+rep.Versions+rep.Purged != 0 {
				t.Errorf("a pass while it is away: %+v", rep)
			}
		}
		if got := s.facts(t, rtFilm); got != facts {
			t.Errorf("the title is\n%s\nand was\n%s", got, facts)
		}
		back()
		if now := storagetest.Files(t, s.two.Media); now != was {
			t.Errorf("the storage holds\n%s\nand held\n%s", now, was)
		}
		if rep := s.pass(t); rep.Originals != 1 || rep.Failed != 0 {
			t.Errorf("the storage is back: %+v, %s", rep, s.step(t, rtFilm))
		}
	})
}

// The storage goes right before a retirement's event is written: the original
// stays, no step fails, and the job goes on once it is back.
func TestL_C23_ARetirementWaitsForItsStorage(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		was := recording
		t.Cleanup(func() { recording = was })
		var back func()
		recording = func() {
			recording = was
			back = take(s.two.Media)
		}
		if rep := s.passKeeping(t); rep.Originals != 0 || back == nil {
			t.Fatalf("the pass the storage left: %+v", rep)
		}
		if step := s.step(t, rtFilm); strings.HasPrefix(step, "failed") || strings.Contains(step, " 1 error") {
			t.Errorf("the retire step: %s", step)
		}
		back()
		if o := s.source(t, rtSource); o.State == SourceDeleted || !exists(s.original) {
			t.Errorf("the original: %s, there %v", o.State, exists(s.original))
		}
		s.r = NewRetirer(s.st.Pool(), s.cfg, s.r.steps) // none of its rests
		if rep := s.pass(t); rep.Originals != 1 || rep.Failed != 0 {
			t.Errorf("the storage is back: %+v, %s", rep, s.step(t, rtFilm))
		}
	})
}

// A list passes over the titles of a storage that is away, and none of them has
// failed.
func TestL_C23_AListPassesOverAStorageThatIsAway(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		l := listFixtureOf(t, s.retireFixture)
		dry, _ := l.dry(t, rtFilm)
		if dry.WouldRetire != 1 {
			t.Fatalf("the dry run: %+v", dry)
		}
		if _, err := l.l.Start(context.Background(), ListRequest{FromRun: dry.ID, By: "an-admin"}); err != nil {
			t.Fatal(err)
		}
		facts, back := s.facts(t, rtFilm), take(s.two.Media)
		if err := l.l.Work(context.Background()); err != nil {
			t.Fatal(err)
		}
		run, items := l.latest(t)
		if run.Retired != 0 || run.Failed != 0 || len(items) != 1 || strings.HasPrefix(said(items[0]), "failed") ||
			strings.HasPrefix(said(items[0]), "retired") {
			t.Errorf("the list: %+v %q", run, said(items[0]))
		}
		if got := s.facts(t, rtFilm); got != facts {
			t.Errorf("the title is\n%s\nand was\n%s", got, facts)
		}
		back()
		if !exists(s.original) {
			t.Error("the original is gone")
		}
	})
}

// aReplaced is a version of the film on the storage fast that another took the
// place of, its grace over.
func (s *stored) aReplaced(t *testing.T) string {
	t.Helper()
	const id = "de000000-0000-4000-8000-000000000001"
	dir := VersionDir(s.fast.MovieDir(ltFilm), id)
	librarytest.WriteVersion(t, dir, librarytest.Version{VersionID: id, PackageID: "ee000000-0000-4000-8000-000000000001",
		SourceIDs: []string{ltSource}, CreatedAt: "2026-10-06T10:00:00Z", Package: packageRecord(s.pkg)})
	s.execSQL(t, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state, packageid, dir, completedat, supersededat)
		VALUES ($1, $2, ARRAY[]::varchar[], 'superseded', 'ee000000-0000-4000-8000-000000000001', $3, now() - interval '9 days', now() - interval '99 hours')`,
		id, ltFilm, dir)
	return dir
}

// The removal of a replaced version waits for its storage, its time not counted
// anew, and that of another storage's goes on.
func TestL_C23_AReplacedVersionWaitsForItsStorage(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		s.set(t, SettingOriginals, OriginalsKeep)
		s.set(t, SettingSupersededGrace, "0")
		_, first := s.aSuperseded(t, 1)
		further := s.aReplaced(t)
		facts, back := s.facts(t, ltFilm), take(s.two.Fast)
		if rep := s.pass(t); rep.Versions != 1 || rep.Failed != 0 || exists(first) {
			t.Errorf("with the further storage away: %+v, the first one's there %v", rep, exists(first))
		}
		if got := s.facts(t, ltFilm); got != facts {
			t.Errorf("the title is\n%s\nand was\n%s", got, facts)
		}
		back()
		if !exists(further) {
			t.Fatal("the version of the storage that was away is gone")
		}
		_, first = s.aSuperseded(t, 2)
		facts, back = s.facts(t, rtFilm), take(s.two.Media)
		if rep := s.pass(t); rep.Versions != 1 || rep.Failed != 0 || exists(further) {
			t.Errorf("with the first storage away: %+v, the further one's there %v", rep, exists(further))
		}
		if got := s.facts(t, rtFilm); got != facts {
			t.Errorf("the title is\n%s\nand was\n%s", got, facts)
		}
		back()
		if rep := s.pass(t); rep.Versions != 1 || exists(first) {
			t.Errorf("both are back: %+v, there %v", rep, exists(first))
		}
	})
}

// A disk that is slow is not one that is away: a change that takes longer than
// a storage that does not answer is waited for is carried out, while the other
// storage is away.
func TestL_C23_ASlowDiskIsNotOneThatIsAway(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		s.set(t, SettingOriginals, OriginalsKeep)
		s.set(t, SettingSupersededGrace, "0")
		_, first := s.aSuperseded(t, 1)
		back := take(s.two.Fast)
		slowed := false
		s.two.Slow(func(op, path string) time.Duration {
			if slowed || op != "mkdir" || !strings.HasPrefix(path, s.two.Media+"/") {
				return 0
			}
			slowed = true
			return 2 * storagetest.Limit
		})
		if rep := s.pass(t); !slowed || rep.Versions != 1 || rep.Failed != 0 || exists(first) {
			t.Errorf("a slow change %t: %+v, the version there %v", slowed, rep, exists(first))
		}
		back()
	})
}

// Each storage has a trash and a folder of old packages of its own: those of one
// that is away are not emptied, and go once it is back.
func TestL_C23_TheTrashOfAnAwayStorageIsNotEmptied(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		s.set(t, SettingOriginals, OriginalsKeep)
		long := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
		media, both := s.p, map[string][]string{}
		for id, p := range map[string]Paths{"a": media, "b": s.fast} {
			s.retireFixture.p = p
			trash := s.inTrash(t, id, long, long)
			old := filepath.Join(p.LegacyDay(long), "packages/old.txt")
			librarytest.Write(t, old, []byte("x"))
			both[p.Root] = []string{trash, old}
		}
		s.retireFixture.p = media
		here := func(root string) (n int) {
			for _, path := range both[root] {
				if exists(path) {
					n++
				}
			}
			return n
		}
		back := take(s.two.Fast)
		if rep := s.pass(t); rep.Purged != 2 || rep.Failed != 0 || here(s.two.Media) != 0 {
			t.Errorf("the first storage's: %+v, %d there", rep, here(s.two.Media))
		}
		back()
		if here(s.two.Fast) != 2 {
			t.Fatal("the trash of the storage that was away was emptied")
		}
		if rep := s.pass(t); rep.Purged != 2 || here(s.two.Fast) != 0 {
			t.Errorf("once it is back: %+v, %d there", rep, here(s.two.Fast))
		}
	})
}

// The check of a version is not begun while its storage is away, and one that is
// under way then ends without a result: it is due as before.
func TestL_C23_AVersionIsNotCheckedWhileItsStorageIsAway(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		now := verifyClock
		v := verifierOf(s.retireFixture, &now)
		back := take(s.two.Fast)
		if rep := verifyPass(t, v); rep.Verified != 1 || rep.Left != 0 || verifiedOf(t, s.retireFixture, ltVersion) != "-" {
			t.Errorf("while it is away: %+v", rep)
		}
		back()
		read := v.read
		v.read = func(ctx context.Context, dir string, full bool) (*Chain, error) {
			back = take(s.two.Fast)
			return read(ctx, dir, full)
		}
		if rep := verifyPass(t, v); rep.Verified+rep.Left+rep.Changed != 0 || len(v.left) != 0 {
			t.Errorf("one under way: %+v, left %v", rep, v.left)
		}
		back()
		v.read = read
		if rep := verifyPass(t, v); rep.Verified != 1 || verifiedOf(t, s.retireFixture, ltVersion) == "-" {
			t.Errorf("once it is back: %+v", rep)
		}
	})
}

// What is to be written on a storage that is away stays owed, and the rest goes
// on; a deleted person's folder goes only where it was looked for.
func TestL_C23_WhatIsToBeWrittenStaysOwed(t *testing.T) {
	const person = "aaaa1111-0000-4000-8000-000000000001"
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		s.execSQL(t, `UPDATE com_nalet_katalog_items SET recordedat = now(), libraryprojectedat = NULL, modifiedat = now()`)
		s.execSQL(t, `INSERT INTO com_nalet_katalog_deleteditems (id, type, title, deletedby, deletedat)
			VALUES ($1, 'person', 'A Person', 'test', now())`, person)
		folder := s.p.PersonDir(person)
		for _, dir := range []string{s.p.MovieDir(rtFilm), s.fast.MovieDir(ltFilm)} {
			librarytest.Write(t, filepath.Join(dir, ItemFile), []byte("{}"))
		}
		librarytest.Write(t, filepath.Join(folder, "person.json"), []byte("{}"))
		p := NewProjector(s.st.Pool(), s.cfg)
		owed := func() string {
			var ids string
			if err := s.st.Pool().QueryRow(context.Background(), `SELECT COALESCE(string_agg(id, ' ' ORDER BY id), '')
				FROM com_nalet_katalog_items WHERE libraryprojectedat IS NULL`).Scan(&ids); err != nil {
				t.Fatal(err)
			}
			return ids
		}
		back := take(s.two.Media)
		if n, _, err := p.Pass(context.Background()); n != 1 || StorageAway(err) == nil || owed() != rtFilm {
			t.Errorf("with the first storage away: %d, %v, owed %q", n, err, owed())
		}
		if !exists(filepath.Join(s.fast.MovieDir(ltFilm), "metadata.json")) {
			t.Error("the title of the other storage is not written")
		}
		back()
		if !exists(folder) {
			t.Fatal("the person's folder is gone")
		}
		s.execSQL(t, `UPDATE com_nalet_katalog_items SET libraryprojectedat = NULL`)
		back = take(s.two.Fast)
		if n, _, err := p.Pass(context.Background()); n != 1 || err != nil || owed() != ltFilm || exists(folder) {
			t.Errorf("with the further storage away: %d, %v, owed %q, the person's folder there %v", n, err, owed(), exists(folder))
		}
		back()
		if n, _, err := p.Pass(context.Background()); n != 1 || err != nil || owed() != "" {
			t.Errorf("both are back: %d, %v, owed %q", n, err, owed())
		}
	})
}

// A subtitle attached to a title is taken from it only while the title's
// storage is there: its file goes with its row.
func TestL_C23_AnAttachedSubtitleStaysWhileItsStorageIsAway(t *testing.T) {
	eachAway(t, func(t *testing.T, s *stored, take func(string) func()) {
		ctx := context.Background()
		sub, _, err := Attach(ctx, s.st.Pool(), ltFilm, Attachment{VTT: []byte("WEBVTT\n\n00:01.000 --> 00:02.000\nHello\n"),
			Language: "de", Origin: OriginProvider, By: "someone"}, time.Now())
		if err != nil || !exists(sub.Path) {
			t.Fatalf("attached: %v, %+v", err, sub)
		}
		back := take(s.two.Fast)
		err = Detach(ctx, s.st.Pool(), s.cfg, ltFilm, sub.ID, "someone", false)
		if no := new(storage.Refused); !errors.As(err, &no) || no.Code != storage.RefusedAway {
			t.Errorf("while it is away: %v", err)
		}
		back()
		if n := storetest.Count(t, s.st, `SELECT count(*) FROM com_nalet_katalog_subtitleassets WHERE id = $1`, sub.ID); n != 1 || !exists(sub.Path) {
			t.Errorf("%d rows, the file there %v", n, exists(sub.Path))
		}
		if err := Detach(ctx, s.st.Pool(), s.cfg, ltFilm, sub.ID, "someone", false); err != nil || exists(sub.Path) {
			t.Errorf("once it is back: %v, the file there %v", err, exists(sub.Path))
		}
	})
}

// With one storage no title is asked for its own: what works through titles asks
// the database what it asked before, and no disk.
func TestL_C23_WithOneStorageNoTitleIsLeftOut(t *testing.T) {
	storage.Hook(t, storage.Hooks{Before: func(op, path string) { t.Errorf("%s of %s", op, path) }})
	p := testPaths
	ctx := context.Background()
	for _, got := range []string{p.KeptThere(ctx, "i"), p.TitleThere(ctx, "i.id"), p.TitleSteady(ctx, "i.id")} {
		if got != "true" {
			t.Errorf("the condition is %s", got)
		}
	}
	if away, err := p.AwayLately(ctx, nil, "any"); away || err != nil {
		t.Errorf("it was away: %v, %v", away, err)
	}
}

// A migration's run is of a library on one storage: while there are several it
// is neither gone on with nor taken back.
func TestL_C23_NoMigrationRunsWithSeveralStorages(t *testing.T) {
	s := newStored(t)
	if err := os.MkdirAll(filepath.Join(s.p.MigrationTop(), "run-1/units"), 0o755); err != nil {
		t.Fatal(err)
	}
	m, err := NewMigration(s.st.Pool(), s.cfg, "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Filled(context.Background(), nil); !errors.Is(err, ErrSeveralStorages) {
		t.Errorf("a run: %v", err)
	}
	if _, err := m.Revert(context.Background(), nil); !errors.Is(err, ErrSeveralStorages) {
		t.Errorf("a run taken back: %v", err)
	}
}
