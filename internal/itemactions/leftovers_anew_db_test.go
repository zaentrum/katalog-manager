package itemactions

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/store"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// seams has the judged list, and each folder moved aside, call looked and
// aside for the rest of the test.
func seams(t *testing.T, looked func(), aside func(path string)) {
	t.Helper()
	wasLooked, wasMoved := leftoversJudged, movedAside
	t.Cleanup(func() { leftoversJudged, movedAside = wasLooked, wasMoved })
	leftoversJudged, movedAside = looked, aside
}

// leftover is a removed title's folder of kind, aged so that it is REMOVABLE.
func (l *leftLibrary) leftover(t *testing.T, kind string) string {
	t.Helper()
	l.movie(t, lfGone, "A Film")
	l.remove(t, lfGone)
	var dir string
	if kind == leftHandoff {
		dir = write(t, l.handoff(lfGone), "prepared.mkv")
	} else {
		dir = l.packageFiles(t, lfGone)
	}
	age(t, longAgo, dir)
	return dir
}

// keptOne says that res removed nothing and kept the folder at path alone, in
// state.
func keptOne(t *testing.T, when string, res graph.LeftoverRemoval, path, state string) {
	t.Helper()
	if res.Removed != 0 || len(res.Kept) != 1 || res.Kept[0].Path != path || res.Kept[0].State != state {
		t.Errorf("%s: %+v; want %s kept as %s", when, res.Kept, path, state)
		for _, k := range res.Kept {
			t.Logf("%s: %s %s %s", when, k.State, k.Path, derefTest(k.Detail))
		}
	}
}

// What comes to hold a folder after the list was made, or once it is taken out
// of its place, keeps it: it lies where it lay, and what was put there too.
func TestWhatComesToAFolderAsItGoesKeepsIt(t *testing.T) {
	vid := "9" + lfGone[1:]
	attached := "subs/attached-" + strings.Repeat("ab", 32) + ".en.vtt"
	for _, c := range []struct{ layout, kind, file, state string }{
		{"legacy", leftHandoff, "A Film.mkv", leftOriginal},
		{"v2", leftHandoff, "A Film.mkv", leftOriginal},
		{"legacy", leftPackage, "A Film.mkv", leftOriginal},
		{"legacy", leftPackage, attached, leftRestorable},
		{"v2", leftPackage, "versions/" + vid + "/original.mkv", leftOriginal},
		{"v2", leftPackage, "versions/" + vid + "/" + attached, leftRestorable},
		{"v2", leftPackage, "item.json", leftRestorable},
	} {
		for _, aside := range []bool{false, true} {
			when := c.layout + " " + c.kind + " " + c.file + " after the list"
			if aside {
				when = c.layout + " " + c.kind + " " + c.file + " once aside"
			}
			l := newLeftLibrary(t, c.layout)
			dir := l.leftover(t, c.kind)
			moved := 0
			seams(t, func() {
				if !aside {
					write(t, dir, c.file)
				}
			}, func(at string) {
				moved++
				if aside {
					write(t, at, c.file)
				}
			})
			res := l.removeLeft(t, lfGone)
			keptOne(t, when, res, dir, c.state)
			if len(res.Kept) == 1 && strings.Contains(derefTest(res.Kept[0].Detail), ".removing") {
				t.Errorf("%s: the detail names a place it is not in: %s", when, derefTest(res.Kept[0].Detail))
			}
			kept(t, when, filepath.Join(dir, c.file))
			if !aside && moved != 0 {
				t.Errorf("%s: what may not go was moved", when)
			}
		}
	}
}

// A folder is judged anew right before it goes, also one that waits while
// another of its id goes; and a folder of the id written meanwhile keeps the
// one about to go too.
func TestAFolderWrittenWhileAnotherGoesStays(t *testing.T) {
	for _, fresh := range []bool{false, true} {
		l := newLeftLibrary(t, "legacy")
		pack := l.leftover(t, leftPackage)
		other := write(t, filepath.Join(l.cfg.PackagesRoot, "items", lfGone[:2], lfGone), "manifest.json")
		age(t, longAgo, other)
		moved := []string{}
		seams(t, func() {}, func(at string) {
			moved = append(moved, at)
			if len(moved) == 1 {
				write(t, pack, "A Film.mkv")
				if !fresh { // copied in with the times it had
					age(t, longAgo, pack)
				}
			}
		})
		res := l.removeLeft(t, lfGone)
		states := map[string]string{}
		for _, k := range res.Kept {
			states[k.Path] = k.State
		}
		want, gone := map[string]string{pack: leftOriginal}, 1
		if fresh {
			want, gone = map[string]string{pack: leftOriginal, other: leftWritten}, 0
		}
		if int(res.Removed) != gone || !maps.Equal(states, want) {
			t.Errorf("fresh %v: removed %d, kept %v; want %d, %v", fresh, res.Removed, states, gone, want)
		}
		if !slices.Equal(moved, []string{asideOf(other)}) {
			t.Errorf("fresh %v: moved %q, want the other alone", fresh, moved)
		}
		if exists(other) == (gone == 1) {
			t.Errorf("fresh %v: the other is there: %v", fresh, exists(other))
		}
		kept(t, "written meanwhile", filepath.Join(pack, "A Film.mkv"), filepath.Join(pack, "manifest.json"))
	}
}

// A folder above that becomes a link after the list was made, or once the
// folder is aside, leads nowhere a deletion goes.
func TestALinkThatTakesAFoldersPlaceAboveIsNotFollowed(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, kind := range []string{leftHandoff, leftPackage} {
			for _, aside := range []bool{false, true} {
				l := newLeftLibrary(t, layout)
				dir := l.leftover(t, kind)
				above, away := filepath.Dir(dir), filepath.Join(filepath.Dir(l.cfg.PackagesRoot), "away")
				swap := func() {
					if err := os.Rename(above, away); err != nil {
						t.Fatal(err)
					}
					link(t, away, above)
				}
				seams(t, func() {
					if !aside {
						swap()
					}
				}, func(string) {
					if aside {
						swap()
					}
				})
				when := layout + " " + kind
				res := l.removeLeft(t, lfGone)
				keptOne(t, when, res, dir, leftLink)
				kept(t, when, filepath.Join(away, lfGone))
			}
		}
	})
}

// A folder made again after the list was made is another, and stays, however
// old what is in it says it is.
func TestAFolderMadeAgainStays(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, kind := range []string{leftHandoff, leftPackage} {
			when := layout + " " + kind
			l := newLeftLibrary(t, layout)
			dir := l.leftover(t, kind)
			first := filepath.Join(filepath.Dir(l.cfg.PackagesRoot), "first")
			seams(t, func() {
				if err := os.Rename(dir, first); err != nil {
					t.Fatal(err)
				}
				if kind == leftHandoff {
					write(t, dir, "prepared.mkv")
				} else {
					l.packageFiles(t, lfGone)
				}
				age(t, longAgo, dir)
			}, func(string) {})
			res := l.removeLeft(t, lfGone)
			keptOne(t, when, res, dir, leftWritten)
			kept(t, when, dir, first)
		}
	})
}

// What is made in a folder's place once it is aside is not replaced: the one
// aside stays beside it when it is kept, and both are said.
func TestNothingIsPutBackOverWhatTookAFoldersPlace(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, kind := range []string{leftHandoff, leftPackage} {
			// an empty folder takes its place, and the one aside is not to go
			when := layout + " " + kind + ": kept, its place taken"
			l := newLeftLibrary(t, layout)
			dir := l.leftover(t, kind)
			var made os.FileInfo
			seams(t, func() {}, func(at string) {
				write(t, at, "A Film.mkv")
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				age(t, longAgo, dir)
				made, _ = os.Lstat(dir)
			})
			res := l.removeLeft(t, lfGone)
			keptOne(t, when, res, asideOf(dir), leftOriginal)
			kept(t, when, filepath.Join(asideOf(dir), "A Film.mkv"))
			if now, err := os.Lstat(dir); err != nil || !os.SameFile(made, now) {
				t.Errorf("%s: what took its place was replaced", when)
			}

			// a worker writes in its place: it may be at work on the one aside
			when = layout + " " + kind + ": written in its place"
			l = newLeftLibrary(t, layout)
			dir = l.leftover(t, kind)
			seams(t, func() {}, func(string) { write(t, dir, "prepared.mkv") })
			res = l.removeLeft(t, lfGone)
			keptOne(t, when, res, asideOf(dir), leftWritten)
			kept(t, when, asideOf(dir), filepath.Join(dir, "prepared.mkv"))

			// the one aside goes, and what took its place is said
			when = layout + " " + kind + ": deleted, its place taken"
			l = newLeftLibrary(t, layout)
			dir = l.leftover(t, kind)
			seams(t, func() {}, func(string) {
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				age(t, longAgo, dir)
			})
			res = l.removeLeft(t, lfGone)
			if res.Removed != 1 || len(res.Kept) != 1 || res.Kept[0].Path != dir || res.Kept[0].State != leftWritten {
				t.Errorf("%s: %+v; want one removed, %s kept as written", when, res, dir)
			}
			kept(t, when, dir)
			allGone(t, when, asideOf(dir))
		}
	})
}

// A folder in the way of the place aside keeps the one about to go, and is named
// by its own path.
func TestAFolderInTheWayOfThePlaceAsideIsNamed(t *testing.T) {
	l := newLeftLibrary(t, "v2")
	dir := l.leftover(t, leftPackage)
	seams(t, func() { write(t, asideOf(dir), "manifest.json") }, func(string) {})
	res := l.removeLeft(t, lfGone)
	keptOne(t, "in the way", res, dir, leftInUse)
	if len(res.Kept) == 1 && !strings.Contains(derefTest(res.Kept[0].Detail), asideOf(dir)+", which a removal left, is in the way") {
		t.Errorf("the detail does not name what is in the way: %s", derefTest(res.Kept[0].Detail))
	}
	kept(t, "in the way", dir, filepath.Join(asideOf(dir), "manifest.json"))
}

// An id the catalog takes in again while its folders go keeps them.
func TestAnIdTakenInAsItsFoldersGoKeepsThem(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, kind := range []string{leftHandoff, leftPackage} {
			l := newLeftLibrary(t, layout)
			dir := l.leftover(t, kind)
			// inserted without the id's lock, which the removal holds
			seams(t, func() { storetest.AddItem(t, l.st, lfGone, "movie", "A Film", "") }, func(string) {})
			res := l.removeLeft(t, lfGone)
			keptOne(t, layout+" "+kind, res, dir, leftInUse)
			kept(t, "taken in again", dir)
		}
	})
}

// A folder left aside by a removal that was cut off is listed again, and goes
// from where it lies.
func TestAFolderLeftAsideByACutOffRemovalIsFoundAgain(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, kind := range []string{leftHandoff, leftPackage} {
			when := layout + " " + kind
			l := newLeftLibrary(t, layout)
			dir := l.leftover(t, kind)
			seams(t, func() {}, func(string) { panic("cut off") })
			func() {
				defer func() {
					if recover() == nil {
						t.Errorf("%s: it was not moved aside", when)
					}
				}()
				_, _ = l.svc.RemoveLeftovers(context.Background(), lfGone)
			}()
			allGone(t, when+": in its place", dir)
			l.listed(t, when+": cut off", "", map[string]string{asideOf(dir): leftRemovable})
			moved := 0
			seams(t, func() {}, func(string) { moved++ })
			if res := l.removeLeft(t, lfGone); res.Removed != 1 || len(res.Kept) != 0 || moved != 0 {
				t.Errorf("%s: %+v, moved %d times; want it removed where it lies", when, res, moved)
			}
			allGone(t, when, asideOf(dir), asideOf(asideOf(dir)))
		}
	})
}

// A handoff written before the removal of its title is removable only when that
// removal asked to delete packages; else it was kept, or nothing tells.
func TestAHandoffItsRemovalKeptStays(t *testing.T) {
	const older = 100 * time.Hour // the removals are told 72h ago
	both(t, func(t *testing.T, layout string) {
		for _, c := range []struct {
			name, state string
			remove      func(t *testing.T, l *leftLibrary)
		}{
			{"kept by the removal", leftKept, func(t *testing.T, l *leftLibrary) {
				if _, err := l.svc.RemoveItem(context.Background(), lfGone, true, false, ""); err != nil {
					t.Fatal(err)
				}
			}},
			{"not known what was asked", leftKept, func(t *testing.T, l *leftLibrary) {
				if _, err := l.st.DeleteItems(context.Background(), []string{lfGone}, store.Deletion{By: "test"}); err != nil {
					t.Fatal(err)
				}
			}},
			{"asked for packages before it was taken in again", leftKept, func(t *testing.T, l *leftLibrary) {
				if _, err := l.svc.RemoveItem(context.Background(), lfGone, true, true, ""); err != nil {
					t.Fatal(err)
				}
				l.movie(t, lfGone, "A Film")
				storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby)
					VALUES ($1, $2, 'trailer', 'Trailer', 'api')`, lfExtra, lfGone)
				if _, err := l.svc.RemoveItem(context.Background(), lfGone, true, false, ""); err != nil {
					t.Fatal(err)
				}
			}},
			{"asked for packages", leftRemovable, func(t *testing.T, l *leftLibrary) {
				if _, err := l.svc.RemoveItem(context.Background(), lfGone, false, true, ""); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			l := newLeftLibrary(t, layout)
			l.movie(t, lfGone, "A Film")
			storetest.Exec(t, l.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby)
				VALUES ($1, $2, 'trailer', 'Trailer', 'api')`, lfExtra, lfGone)
			c.remove(t, l)
			l.removedEarlier(t, 72*time.Hour)
			handoffs := map[string]string{lfGone: l.handoff(lfGone), lfExtra: l.handoff("extra-" + lfExtra)}
			for id, dir := range handoffs {
				write(t, dir, "prepared.mkv")
				age(t, older, dir)
				l.listed(t, layout+": "+c.name, id, map[string]string{dir: c.state})
				res := l.removeLeft(t, id)
				if went := res.Removed == 1; went != (c.state == leftRemovable) || exists(dir) == went {
					t.Errorf("%s: %s: %+v, there: %v", layout, c.name, res, exists(dir))
				}
			}
		}
	})
}

// judgedFolder is a folder with a file in it, to delete by clearJudged.
func judgedFolder(t *testing.T) (root string, at spot) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := write(t, filepath.Join(root, "ab", "folder"), "file")
	return root, spot{path: dir, real: dir, stop: root}
}

func TestClearJudged(t *testing.T) {
	// asked in its place and aside, and deleted
	_, at := judgedFolder(t)
	var asked []string
	why, err := clearJudged(at, func(now spot) (string, error) {
		asked = append(asked, now.path)
		return "", nil
	})
	if why != "" || err != nil || !slices.Equal(asked, []string{at.path, asideOf(at.path)}) {
		t.Errorf("deleted: %q, %v, asked %q", why, err, asked)
	}
	allGone(t, "deleted", at.path, asideOf(at.path))

	broken := errors.New("cannot say")
	for _, c := range []struct {
		name string
		at   int // the answer that keeps
		err  error
	}{{"kept in its place", 1, nil}, {"kept aside", 2, nil}, {"not told in its place", 1, broken}, {"not told aside", 2, broken}} {
		_, at := judgedFolder(t)
		n, moved := 0, 0
		seams(t, func() {}, func(string) { moved++ })
		why, err := clearJudged(at, func(spot) (string, error) {
			if n++; n < c.at {
				return "", nil
			}
			if c.err != nil {
				return "", c.err
			}
			return "it stays", nil
		})
		if c.err == nil && (why != "it stays" || err != nil) || c.err != nil && !errors.Is(err, c.err) {
			t.Errorf("%s: %q, %v", c.name, why, err)
		}
		if moved != c.at-1 {
			t.Errorf("%s: moved %d times", c.name, moved)
		}
		kept(t, c.name, filepath.Join(at.path, "file"))
		allGone(t, c.name, asideOf(at.path))
	}

	// a folder above becomes a link while it is judged, in its place or aside:
	// nothing is moved through one, and nothing deleted
	for _, call := range []int{1, 2} {
		root, at := judgedFolder(t)
		above, away := filepath.Join(root, "ab"), filepath.Join(root, "away")
		n, moved := 0, 0
		seams(t, func() {}, func(string) { moved++ })
		why, err := clearJudged(at, func(spot) (string, error) {
			if n++; n == call {
				if err := os.Rename(above, away); err != nil {
					t.Fatal(err)
				}
				link(t, away, above)
			}
			return "", nil
		})
		if !strings.Contains(why, "link") || err != nil || moved != call-1 {
			t.Errorf("a link at answer %d: %q, %v, moved %d times", call, why, err, moved)
		}
		kept(t, "behind a link", filepath.Join(away, "folder", "file"))
	}

	// one in the way of the place aside
	_, at = judgedFolder(t)
	write(t, asideOf(at.path), "other")
	if why, err := clearJudged(at, func(spot) (string, error) { return "", nil }); !strings.Contains(why, "in the way") || err != nil {
		t.Errorf("in the way: %q, %v", why, err)
	}
	kept(t, "in the way", filepath.Join(at.path, "file"), filepath.Join(asideOf(at.path), "other"))

	// its place taken while it is aside: it stays there
	_, at = judgedFolder(t)
	n := 0
	why, err = clearJudged(at, func(spot) (string, error) {
		if n++; n == 1 {
			return "", nil
		}
		if err := os.Mkdir(at.path, 0o755); err != nil {
			t.Fatal(err)
		}
		return "it stays", nil
	})
	if why != "it stays" || err == nil || !strings.Contains(err.Error(), "could not go back") {
		t.Errorf("its place taken: %q, %v", why, err)
	}
	kept(t, "its place taken", filepath.Join(asideOf(at.path), "file"), at.path)
	allGone(t, "its place taken", filepath.Join(at.path, "file"))
}

// A series whose folder is a link all along is removed as before: the episodes'
// folders behind it go, and the folder and the link with them. The folder of an
// episode the catalog does not have keeps both, as in a folder of its own, and
// nothing goes behind a link that leads to another id's folder.
func TestASeriesFolderThatIsALinkGivesUpItsEpisodes(t *testing.T) {
	ctx := context.Background()
	for _, files := range []bool{false, true} {
		for _, c := range []struct {
			behind  string
			unknown bool
		}{{"behind", false}, {"behind", true}, {filepath.Join("series", lfGone[:2], lfGone), false}} {
			when := fmt.Sprintf("files %v, %+v", files, c)
			r := newRemoving(t, "v2")
			dir, behind := r.p.SeriesDir(series), filepath.Join(r.p.Root, c.behind) // in the library, as a removal asks
			never := filepath.Join("episodes", lfNever)
			if c.unknown {
				write(t, filepath.Join(dir, never), "metadata.json", "original.mkv")
			}
			if err := os.MkdirAll(filepath.Dir(behind), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(dir, behind); err != nil {
				t.Fatal(err)
			}
			link(t, behind, dir)
			stays := c.unknown || c.behind != "behind"
			plan, err := r.svc.PreviewRemoval(ctx, series)
			if err != nil || says(plan.Kept, dir) != stays {
				t.Errorf("%s: PreviewRemoval: %+v, %v", when, plan, err)
			}
			res, err := r.svc.RemoveItem(ctx, series, files, true, "")
			if err != nil || !res.Deleted || says(res.Errors, dir) != stays || !stays && len(res.Errors) != 0 {
				t.Errorf("%s: %+v, %v", when, res, err)
			}
			if exists(behind) != stays || exists(dir) != stays {
				t.Errorf("%s: the folder is there: %v, the link: %v", when, exists(behind), exists(dir))
			}
			for _, id := range rmEpisodes {
				if exists(filepath.Join(behind, "episodes", id)) {
					t.Errorf("%s: the folder of %s is left behind the link", when, id)
				}
			}
			if c.unknown {
				if !says(plan.Kept, filepath.Join(dir, never)) || !says(res.Errors, filepath.Join(dir, never)) {
					t.Errorf("%s: the unknown episode is not named: %q, %q", when, plan.Kept, res.Errors)
				}
				kept(t, when, filepath.Join(behind, never, "original.mkv"), filepath.Join(behind, never, "metadata.json"))
			}
		}
	}
}

// A series' folder that a removal cut off left aside goes when the removal is
// asked again, and back to its place when that one keeps the packages.
func TestASeriesFolderLeftAsideIsFoundAgain(t *testing.T) {
	ctx := context.Background()
	for _, packages := range []bool{true, false} {
		r := newRemoving(t, "v2")
		for _, id := range rmEpisodes { // which went before it
			if _, err := r.svc.RemoveItem(ctx, id, true, true, ""); err != nil {
				t.Fatal(err)
			}
		}
		dir := r.p.SeriesDir(series)
		write(t, dir, "item.json")
		if err := os.Rename(dir, asideOf(dir)); err != nil {
			t.Fatal(err)
		}
		plan, err := r.svc.PreviewRemoval(ctx, series)
		if err != nil || plan.Packages != 1 || len(plan.Kept) != 0 {
			t.Errorf("PreviewRemoval: %+v, %v", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, series, true, packages, "")
		if err != nil || !res.Deleted || says(res.Errors, dir) == packages || exists(dir) == packages || exists(asideOf(dir)) {
			t.Errorf("packages %v: %+v, %v; in its place: %v, aside: %v", packages, res, err, exists(dir), exists(asideOf(dir)))
		}
	}
}

// A removal's own deletion of a package folder follows no folder above it that
// became a link after the folder was looked up.
func TestARemovalDeletesNoPackageThroughALink(t *testing.T) {
	for _, v2 := range []bool{false, true} {
		for _, files := range []bool{false, true} {
			root, at := judgedFolder(t)
			above, away := filepath.Join(root, "ab"), filepath.Join(root, "away")
			if err := os.Rename(above, away); err != nil {
				t.Fatal(err)
			}
			link(t, away, above)
			stays, err := (&removal{v2: v2, deleteFiles: files}).clear(context.Background(), nil, at, owned{known: map[string]bool{"file": true}})
			if len(stays) != 1 || !strings.Contains(stays[0].text, "link") || err != nil {
				t.Errorf("v2 %v, files %v: %+v, %v", v2, files, stays, err)
			}
			kept(t, "behind a link", filepath.Join(away, "folder", "file"))
		}
	}
}
