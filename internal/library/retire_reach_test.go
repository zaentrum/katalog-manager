package library

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

const rtOther = "0f0f0f0f-1111-4222-8333-444444444444"

// otherAt gives the catalog another title whose file is at path.
func (f *retireFixture) otherAt(t *testing.T, path string) {
	t.Helper()
	storetest.AddItem(t, f.st, rtOther, "movie", "Another Film", "")
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a-other', $1, $2, true)`,
		rtOther, path)
}

// says is what a deletion says of a file another title reaches by the path at.
func says(w librarytest.Way, at string) string {
	switch {
	case w.Untold:
		return "whether it is the file of item " + rtOther + " at " + at + " cannot be told"
	case w.Name == "the same path":
		return "is a file of item " + rtOther + " still"
	}
	return "it is a file of item " + rtOther + " too, by " + at
}

// An original another title reaches, by whatever path, is not retired: its
// source says which title has it, and nothing of it goes, nor is an event
// recorded. So is one of which that cannot be told.
func TestAnOriginalAnotherTitleReachesIsNotRetired(t *testing.T) {
	for _, w := range librarytest.Ways() {
		t.Run(w.Name, func(t *testing.T) {
			f := newRetireFixture(t)
			at := w.To(t, f.original)
			f.otherAt(t, at)
			if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 {
				t.Errorf("the pass: %+v", rep)
			}
			f.kept(t)
			if s := f.source(t, rtSource); !strings.Contains(deref(s.Error), says(w, at)) {
				t.Errorf("its source says %q; want %q", deref(s.Error), says(w, at))
			}
		})
	}
}

// A superseded original is retired by the same question.
func TestASupersededOriginalAnotherTitleReachesIsNotRetired(t *testing.T) {
	for _, w := range librarytest.Ways() {
		t.Run(w.Name, func(t *testing.T) {
			f := newRetireFixtureOf(t, sevenOne, withFiveOne)
			f.supersede(t, true, withFiveOne)
			at := w.To(t, f.original)
			f.otherAt(t, at)
			if rep := f.passKeeping(t); rep.Superseded != 0 {
				t.Errorf("the pass: %+v", rep)
			}
			if s := f.superseded(t, w.Name); !strings.Contains(deref(s.Error), says(w, at)) {
				t.Errorf("its source says %q; want %q", deref(s.Error), says(w, at))
			}
		})
	}
}

// It is asked before the event is recorded: none is that would be taken back.
func TestNoEventIsRecordedOfAnOriginalAnotherTitleReaches(t *testing.T) {
	ctx, now := context.Background(), time.Now().UTC()
	for what, prepare := range map[string]func(t *testing.T) (*retireFixture, error){
		"an original": func(t *testing.T) (*retireFixture, error) {
			f := newRetireFixture(t)
			f.otherAt(t, f.original)
			return f, f.r.prepare(ctx, f.p, f.settings(t), now, &retirement{src: f.source(t, rtSource), itemDir: f.itemDir, auth: byPolicy})
		},
		"a superseded one": func(t *testing.T) (*retireFixture, error) {
			f := newRetireFixtureOf(t, sevenOne, withFiveOne)
			f.supersede(t, true, withFiveOne)
			by := filepath.Join(filepath.Dir(f.original), "by another name.mkv")
			if err := os.Symlink(f.original, by); err != nil {
				t.Fatal(err)
			}
			f.otherAt(t, by)
			rt := &retirement{src: f.source(t, rtSource), itemDir: f.itemDir, auth: Authority{By: SupersededRetiredBy}}
			if rt.superseded, _ = SupersededBy(ctx, f.st.Pool(), rtSource); rt.superseded == "" {
				t.Fatal("it is not superseded")
			}
			return f, f.r.prepareSuperseded(ctx, f.p, f.settings(t), now, rt)
		},
	} {
		if f, err := prepare(t); err == nil || !strings.Contains(err.Error(), "is a file of item "+rtOther) || !exists(f.original) {
			t.Errorf("%s: %v; it is there: %v", what, err, exists(f.original))
		}
	}
}

// The question is asked once more as the original goes, whatever was found
// before its event was recorded, with the trash and without: a title that took
// the file meanwhile keeps it, and the retirement goes on once it does not.
func TestAnOriginalIsAskedForOnceMoreAsItGoes(t *testing.T) {
	ctx := context.Background()
	for _, grace := range []string{"24h", "0"} {
		for _, w := range librarytest.Ways() {
			t.Run("library.trash.grace "+grace+", "+w.Name, func(t *testing.T) {
				f := newRetireFixture(t)
				f.set(t, SettingTrashGrace, grace)
				rt := f.recorded(t)
				at := w.To(t, f.original)
				f.otherAt(t, at)
				err := f.r.deleteFiles(ctx, f.p, f.settings(t), rt)
				if err == nil || !strings.Contains(err.Error(), "the original "+f.original+" stays: ") || !strings.Contains(err.Error(), says(w, at)) {
					t.Errorf("%v; want it kept, saying %q", err, says(w, at))
				}
				if !exists(f.original) || !exists(f.en) || !exists(f.de) {
					t.Error("the original or a subtitle file beside it is gone")
				}
				storetest.Exec(t, f.st, `DELETE FROM com_nalet_katalog_playbackassets WHERE id = 'a-other'`)
				rt.lookedAt(t) // another name of the file is a change of it
				if err := f.r.deleteFiles(ctx, f.p, f.settings(t), rt); err != nil || exists(f.original) {
					t.Errorf("without the other title: %v; the original is there: %v", err, exists(f.original))
				}
			})
		}
	}
}

// A subtitle file beside an original stays where it is when another title
// reaches it, by whatever path; the original and what else came with it goes.
// With one of which it cannot be told what it reaches, the original stays too.
func TestASubtitleFileAnotherTitleReachesStaysWhereItsOriginalWas(t *testing.T) {
	for _, w := range librarytest.Ways() {
		t.Run(w.Name, func(t *testing.T) {
			f := newRetireFixture(t)
			at := w.To(t, f.en)
			storetest.AddItem(t, f.st, rtOther, "movie", "Another Film", "")
			storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s-other', $1, $2, 'srt', 'en')`,
				rtOther, at)
			if w.Untold {
				if rep := f.passKeeping(t); rep.Originals != 0 || rep.Failed != 1 || !exists(f.en) || !exists(f.original) || !exists(f.de) {
					t.Errorf("the pass: %+v; the subtitle files are there: %v, %v; the original: %v", rep, exists(f.en), exists(f.de), exists(f.original))
				}
				return
			}
			if rep := f.pass(t); rep.Originals != 1 || rep.Failed != 0 {
				t.Fatalf("the pass: %+v (%s)", rep, deref(f.source(t, rtSource).Error))
			}
			if !exists(f.en) || exists(f.original) || exists(f.de) {
				t.Errorf("the other title's subtitle file is there: %v; the original: %v; the other subtitle: %v; want it alone",
					exists(f.en), exists(f.original), exists(f.de))
			}
			if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_subtitleassets WHERE id = 's-other' AND path = $1`, at); n != 1 {
				t.Error("the other title's subtitle is not the row it was")
			}
		})
	}
}

// An extra's original another title reaches, by whatever path, stays, with the
// trash and without, and the extra keeps it.
func TestAnExtrasOriginalAnotherTitleReachesStays(t *testing.T) {
	ctx := context.Background()
	for _, grace := range []string{"24h", "0"} {
		for _, w := range librarytest.Ways() {
			t.Run("library.trash.grace "+grace+", "+w.Name, func(t *testing.T) {
				f := newRetireFixture(t)
				f.set(t, SettingTrashGrace, grace)
				f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
				const extra = "e4e4e4e4-0000-4000-8000-000000000004"
				src := anExtra(t, f, extra)
				at := w.To(t, src)
				f.otherAt(t, at)
				rep, err := f.r.Pass(ctx)
				want := says(w, at)
				if rep.Extras != 0 || err == nil || !strings.Contains(err.Error(), "its original "+src+" stays: ") || !strings.Contains(err.Error(), want) {
					t.Errorf("the pass: %+v, %v; want it kept, saying %q", rep, err, want)
				}
				if n := countOf(t, f, `SELECT count(*) FROM com_nalet_katalog_itemextras WHERE id = $1 AND sourcepath = $2 AND sourcedeletedat IS NULL`,
					extra, src); n != 1 || !exists(src) || exists(f.p.ExtraTrashDir(time.Now(), extra)) {
					t.Errorf("the extra keeps its original: %v; it is there: %v", n == 1, exists(src))
				}
			})
		}
	}
}

// taking begins the take-in of another title's file as an ingest writes it, the
// asset before the source, or in the other order; then writes the second. It
// ends after the test or by its commit.
func (f *retireFixture) taking(t *testing.T, assetFirst bool) (tx pgx.Tx, second func() error) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(f.p.Arrivals, "Another Film.mkv")
	librarytest.Write(t, path, []byte("another film"))
	storetest.AddItem(t, f.st, rtOther, "movie", "Another Film", "")
	tx, err := f.st.Pool().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	asset := func() error {
		_, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary) VALUES ('a-other', $1, $2, true)`,
			rtOther, path)
		return err
	}
	source := func() error {
		_, err := f.p.AddSource(ctx, tx, rtOther, path, 12, "sha256:"+strings.Repeat("0", 64))
		return err
	}
	first, second := asset, source
	if !assetFirst {
		first, second = source, asset
	}
	if err := first(); err != nil {
		t.Fatal(err)
	}
	return tx, second
}

// A retirement and a title taken in, which writes its source and its asset in
// either order, never wait for each other: the retirement waits for the take-in
// to end, and both are done.
func TestARetirementAndATakeInWaitForEachOtherInNoCircle(t *testing.T) {
	ctx := context.Background()
	const extra = "e5e5e5e5-0000-4000-8000-000000000005"
	for name, c := range map[string]struct {
		set func(t *testing.T, f *retireFixture) (file string, retire func() error)
	}{
		"an original": {func(t *testing.T, f *retireFixture) (string, func() error) {
			rt := f.recorded(t)
			return f.original, func() error { return f.r.deleteFiles(ctx, f.p, f.settings(t), rt) }
		}},
		"a superseded original": {func(t *testing.T, f *retireFixture) (string, func() error) {
			f.supersede(t, true, withFiveOne)
			return f.original, func() error {
				rep, err := f.r.Pass(ctx)
				if err == nil && rep.Superseded != 1 {
					err = fmt.Errorf("%+v", rep)
				}
				return err
			}
		}},
		"an extra's original": {func(t *testing.T, f *retireFixture) (string, func() error) {
			f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
			storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending' WHERE step = 'subtitle'`)
			return anExtra(t, f, extra), func() error { _, err := f.r.Pass(ctx); return err }
		}},
	} {
		for _, assetFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, the asset first: %v", name, assetFirst), func(t *testing.T) {
				f := newRetireFixtureOf(t, sevenOne, withFiveOne)
				file, retire := c.set(t, f)
				tx, second := f.taking(t, assetFirst)
				done := make(chan error, 1)
				go func() { done <- retire() }()
				storetest.Waiting(t, f.st)
				time.Sleep(1200 * time.Millisecond) // the database looks for a deadlock after a second
				if err := second(); err != nil {
					t.Errorf("the take-in lost: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Error(err)
				}
				if err := <-done; err != nil || exists(file) {
					t.Errorf("the retirement: %v; the file is there: %v", err, exists(file))
				}
			})
			t.Run(fmt.Sprintf("%s, a take-in that does not end, the asset first: %v", name, assetFirst), func(t *testing.T) {
				f := newRetireFixtureOf(t, sevenOne, withFiveOne)
				f.r.fileWait = 200 * time.Millisecond
				file, retire := c.set(t, f)
				f.taking(t, assetFirst)
				err := retire()
				if err == nil || !strings.Contains(err.Error(), file+" stays: whether the catalog holds it still could not be read: ") || !exists(file) {
					t.Errorf("%v; the file is there: %v; want it kept", err, exists(file))
				}
			})
		}
	}
}

// No one writes the catalog's files, nor takes a folder out of its library, while
// a file goes: their locks are held until then, and let go after.
func TestTheLocksAreHeldAsTheFileGoes(t *testing.T) {
	ctx := context.Background()
	f := newRetireFixture(t)
	look, err := LookOf(ctx, f.st.Pool(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	held := func() int {
		return countOf(t, f, `SELECT count(*) FROM pg_locks WHERE granted AND mode = 'ShareLock' AND (relation IN (
				to_regclass('com_nalet_katalog_itemsources'), to_regclass('com_nalet_katalog_playbackassets'),
				to_regclass('com_nalet_katalog_itemextras'), to_regclass('com_nalet_katalog_subtitleassets'))
			OR locktype = 'advisory' AND objsubid = 1 AND classid::bigint << 32 | objid::bigint =
				hashtext('katalog-libraries/' || current_schema())::bigint)`)
	}
	during := 0
	g := Going{Path: f.nfo, Real: f.nfo}
	if hold, err := look.Delete(ctx, f.st.Pool(), g, func() error { during = held(); return nil }); err != nil || hold.Why != "" {
		t.Fatalf("%+v, %v", hold, err)
	}
	if after := held(); during != 5 || after != 0 {
		t.Errorf("%d locks are held as the file goes, want 5; %d after", during, after)
	}
}

// What stays of an original once it is gone, the package of its title, is
// looked for right before it goes: nothing goes for a package that is not there,
// nor a subtitle file whose rendition is not.
func TestNothingGoesForWhatIsNotThere(t *testing.T) {
	ctx := context.Background()
	remove := func(t *testing.T, path string) {
		t.Helper()
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("the version's package", func(t *testing.T) {
		f := newRetireFixture(t)
		rt := f.recorded(t)
		manifest := filepath.Join(f.versionDir, PackageFile)
		remove(t, manifest)
		if err := f.r.deleteFiles(ctx, f.p, f.settings(t), rt); err == nil || !strings.Contains(err.Error(), "what stays in its place is not there: "+manifest) {
			t.Errorf("%v", err)
		}
		if !exists(f.original) || !exists(f.en) || !exists(f.de) {
			t.Error("the original or a subtitle file beside it is gone")
		}
	})
	t.Run("no version", func(t *testing.T) {
		f := newRetireFixture(t)
		rt := f.recorded(t)
		storetest.Exec(t, f.st, `UPDATE com_nalet_katalog_itemversions SET state = 'removed'`)
		if err := f.r.deleteFiles(ctx, f.p, f.settings(t), rt); err == nil || !strings.Contains(err.Error(), "the title has no complete version") || !exists(f.original) {
			t.Errorf("%v; the original is there: %v", err, exists(f.original))
		} else if stays := new(kept); !errors.As(err, &stays) {
			t.Errorf("%v: its event is not taken back", err)
		}
	})
	t.Run("a subtitle's rendition", func(t *testing.T) {
		f := newRetireFixture(t)
		rt := f.recorded(t)
		remove(t, filepath.Join(f.versionDir, "subs/0.vtt"))
		rt.lookedAt(t) // gone before the package was looked at: the original doesn't stay for it here
		if err := f.r.deleteFiles(ctx, f.p, f.settings(t), rt); err != nil || exists(f.original) || !exists(f.en) || exists(f.de) {
			t.Errorf("%v; the original is there: %v; the subtitle file whose rendition is gone: %v; the other: %v", err,
				exists(f.original), exists(f.en), exists(f.de))
		}
	})
	t.Run("an extra's package", func(t *testing.T) {
		f := newRetireFixture(t)
		f.r.extraGate = func(string) (Gate, error) { return Gate{}, nil }
		const extra = "e6e6e6e6-0000-4000-8000-000000000006"
		src := anExtra(t, f, extra)
		beforeExtraMove = func() { remove(t, filepath.Join(ExtraDir(f.itemDir, extra), PackageFile)) }
		defer func() { beforeExtraMove = nil }()
		if rep, err := f.r.Pass(ctx); rep.Extras != 0 || err == nil || !strings.Contains(err.Error(), "what stays in its place is not there") || !exists(src) {
			t.Errorf("the pass: %+v, %v; the extra's original is there: %v", rep, err, exists(src))
		}
	})
}

// The rows of a retirement's own title that name its original keep nothing: its
// source's, and the title's asset of it. A superseded original is no file of
// its title: a title that has it as its file keeps it.
func TestTheOwnRowsOfARetirement(t *testing.T) {
	const path = "/lib/.work/incoming/a.mkv"
	for name, c := range map[string]struct {
		superseded string
		h          Holder
		want       bool
	}{
		"its source":                         {"", Holder{Kind: HolderOriginal, Item: "i", ID: "s", Path: path}, true},
		"another source":                     {"", Holder{Kind: HolderOriginal, Item: "i", ID: "t", Path: path}, false},
		"its title's asset":                  {"", Holder{Kind: HolderAsset, Item: "i", ID: "a", Path: path}, true},
		"its title's asset by another path":  {"", Holder{Kind: HolderAsset, Item: "i", ID: "a", Path: "/m/b"}, false},
		"another title's asset":              {"", Holder{Kind: HolderAsset, Item: "j", ID: "a", Path: path}, false},
		"a superseded one's source":          {"new", Holder{Kind: HolderOriginal, Item: "i", ID: "s", Path: path}, true},
		"the asset of a superseded original": {"new", Holder{Kind: HolderAsset, Item: "i", ID: "a", Path: path}, false},
	} {
		rt := &retirement{src: &Source{ID: "s", ItemID: "i"}, superseded: c.superseded}
		if got := rt.owns(path)(c.h); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// What keeps the original is only what is another's: the title's own rows of
// it, and what the packager wrote, keep nothing.
func TestATitlesOwnRowsKeepNoOriginal(t *testing.T) {
	f := newRetireFixture(t)
	// a manifest and a packaged subtitle that lead nowhere keep nothing
	storetest.AddItem(t, f.st, rtOther, "movie", "Another Film", "")
	circle := filepath.Join(f.itemDir, "circle.vtt")
	if err := os.Symlink("circle.vtt", circle); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind) VALUES ('a-other', $1, $2, false, 'packaged')`,
		rtOther, circle)
	storetest.Exec(t, f.st, `INSERT INTO com_nalet_katalog_subtitleassets (id, item_id, path, format, lang) VALUES ('s-other', $1, $2, 'webvtt', 'en')`,
		rtOther, circle)
	if rep := f.pass(t); rep.Originals != 1 || exists(f.original) || exists(f.en) {
		t.Errorf("the pass: %+v (%s); the original is there: %v", rep, deref(f.source(t, rtSource).Error), exists(f.original))
	}
}
