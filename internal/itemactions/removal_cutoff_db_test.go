package itemactions

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// asides are the folders a removal left aside under the roots of r.
func (r *removing) asides(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, root := range []string{r.cfg.PackagesRoot, r.p.Root} {
		_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				if _, aside := asideName(d.Name()); aside && !slices.Contains(out, path) {
					out = append(out, path)
				}
			}
			return nil
		})
	}
	return out
}

// cutOff runs the removal of target with all that is its and ends it at the nth
// folder it takes out of its place: as a service that is killed does, or with the
// folder above no longer to be written, until free. It answers that folder's
// place.
func (r *removing) cutOff(t *testing.T, target string, nth int, killed bool) (dir string, free func()) {
	t.Helper()
	was, n := movedAside, 0
	free = func() {}
	defer func() {
		movedAside = was
		if p := recover(); p != nil && p != "killed" {
			panic(p)
		}
	}()
	movedAside = func(aside string) {
		if n++; n != nth {
			return
		}
		name, _ := asideName(filepath.Base(aside))
		dir = filepath.Join(filepath.Dir(aside), name)
		if killed {
			panic("killed")
		}
		above := filepath.Dir(aside)
		if err := os.Chmod(above, 0o555); err != nil {
			t.Fatal(err)
		}
		free = func() { _ = os.Chmod(above, 0o755) }
		t.Cleanup(free)
	}
	if res, err := r.svc.RemoveItem(context.Background(), target, true, true, ""); err == nil {
		t.Errorf("the removal was not stopped: %+v", res)
	}
	return dir, free
}

// distinct fails t when a line of lines stands in it twice.
func distinct(t *testing.T, what string, lines []string) {
	t.Helper()
	for i, line := range lines {
		if slices.Contains(lines[:i], line) {
			t.Errorf("%s says twice: %s", what, line)
		}
	}
}

// A removal that ended at any of its folders, the service killed or the storage
// refusing, is finished by the next one, with either layout: the preview counts the
// folder left aside as the package it is, and as the only copy; a removal with the
// packages deletes it, one without puts it back in its place and says so. None is
// left aside, where nobody finds it.
func TestARemovalThatStoppedAtAnyFolderIsFinished(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may write anywhere")
	}
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		folders := map[string]int{"legacy": 4, "v2": 5}[layout] // with v2 the series' too
		for _, killed := range []bool{true, false} {
			for nth := 1; nth <= folders; nth++ {
				for _, tick := range ticks {
					t.Run(fmt.Sprintf("killed %v, at %d, %+v", killed, nth, tick), func(t *testing.T) {
						r := newRemoving(t, layout)
						dir, free := r.cutOff(t, series, nth, killed)
						if !there(asideOf(dir)) || there(dir) {
							t.Fatalf("%s is not left aside", dir)
						}
						free()
						only := 0
						for _, id := range rmEpisodes { // the original of the one it stopped at is gone
							if r.has(t, id) && !(r.original[id] != "" && there(r.original[id])) {
								only++
							}
						}
						plan, err := r.svc.PreviewRemoval(ctx, series)
						if err != nil || plan.Refused != nil || int(plan.Packages) != folders-nth+1 || len(plan.Kept) != 0 ||
							len(plan.OnlyCopies) != only {
							t.Errorf("PreviewRemoval: %+v, %v; want %d packages and %d only copies", plan, err, folders-nth+1, only)
						}
						res, err := r.svc.RemoveItem(ctx, series, tick.files, tick.packages, "")
						if err != nil || !res.Deleted || r.has(t, series) {
							t.Fatalf("RemoveItem: %+v, %v", res, err)
						}
						if left := r.asides(t); len(left) > 0 {
							t.Errorf("left aside: %q; said %q", left, res.Errors)
						}
						if there(dir) == tick.packages || says(res.Errors, dir) == tick.packages {
							t.Errorf("%s is there: %v; said %q", dir, there(dir), res.Errors)
						}
						if tick.packages && (res.PackagesRemoved != plan.Packages || len(res.Errors) != 0) {
							t.Errorf("RemoveItem: %+v; the preview counted %d", res, plan.Packages)
						}
						distinct(t, "the answer", res.Errors)
						r.untouched(t, "another series", rmElsewhere)
					})
				}
			}
		}
	})
}

// A package a stopped removal left aside is, once the title is removed without its
// packages, a folder in its place for the list of leftovers.
func TestAPackageLeftAsideIsListedInItsPlace(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		dir, _ := r.cutOff(t, rmRetired, 1, true)
		if _, err := r.svc.RemoveItem(ctx, rmRetired, true, false, ""); err != nil {
			t.Fatal(err)
		}
		page, err := r.svc.Leftovers(ctx, rmRetired, 10, 0)
		if err != nil || len(page.Rows) != 1 || page.Rows[0].Path != dir || page.Rows[0].State != leftKept && page.Rows[0].State != leftRestorable {
			t.Errorf("Leftovers: %+v, %v; want %s", page, err, dir)
		}
	})
}

// A title packaged again while its package lies aside keeps both folders, whatever
// is asked to go: the preview and the answer name both, and no only copy.
func TestAPackageMadeAgainAndTheOneLeftAsideBothStay(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, tick := range ticks {
			r := newRemoving(t, layout)
			dir, _ := r.cutOff(t, rmRetired, 1, true)
			again := filepath.Join(r.pkg[rmRetired], "manifest.json")
			librarytest.Write(t, again, []byte(notOurs))
			plan, err := r.svc.PreviewRemoval(ctx, rmRetired)
			if err != nil || plan.Packages != 0 || len(plan.OnlyCopies) != 0 || !says(plan.Kept, asideOf(dir)) || !says(plan.Kept, ": "+dir+" stays") {
				t.Errorf("PreviewRemoval: %+v, %v; want both named", plan, err)
			}
			res, err := r.svc.RemoveItem(ctx, rmRetired, tick.files, tick.packages, "")
			if err != nil || !res.Deleted || res.PackagesRemoved != 0 || len(res.OnlyCopies) != 0 || !says(res.Errors, asideOf(dir)) ||
				says(res.Errors, ": "+dir+" stays") != tick.packages {
				t.Errorf("%+v: %+v, %v; want both named", tick, res, err)
			}
			intact(t, again)
			if !there(asideOf(dir)) {
				t.Errorf("%+v: the package left aside is gone", tick)
			}
		}
	})
}

// A series' folder behind a link that a stopped removal left aside there is named:
// the link leads nowhere then.
func TestALinkedSeriesFolderLeftAsideIsNamed(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "v2")
	from, to := r.p.SeriesDir(series), filepath.Join(r.p.Root, "elsewhere")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	link(t, to, from)
	r.cutOff(t, series, 5, true)
	if !there(asideOf(to)) {
		t.Fatal("it is not left aside")
	}
	plan, err := r.svc.PreviewRemoval(ctx, series)
	if err != nil || !says(plan.Kept, asideOf(to)) {
		t.Errorf("PreviewRemoval: %+v, %v", plan, err)
	}
	res, err := r.svc.RemoveItem(ctx, series, true, true, "")
	if err != nil || !res.Deleted || !says(res.Errors, asideOf(to)) || !there(filepath.Join(asideOf(to), "item.json")) {
		t.Errorf("RemoveItem: %+v, %v", res, err)
	}
}

// What a NAS and an operating system keep in a title's folder, in folders of their
// own too, goes with it, but for a film, a sound or a subtitle there.
func TestWhatANasKeepsInATitlesFolderHoldsItNot(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for in, stays := range map[string]bool{
			".DS_Store":                      false,
			"hls/._master.m3u8":              false,
			"@eaDir/a.jpg":                   false,
			"@eaDir/original.mkv/b.jpg":      false,
			"trickplay/@eaDir/s.jpg/c.jpg":   false,
			".@__thumb/default.jpg":          false,
			"#recycle/x":                     false,
			".AppleDouble/manifest.json":     false,
			"#recycle/holiday.mkv":           true,
			"@eaDir/holiday.MP4":             true,
			"#recycle/deep/holiday.flac":     true,
			"hls/.@__thumb/holiday.en.srt":   true,
			"#recycle/" + rmOther + "/a.mkv": true,
			"#recycle/holiday.rmvb":          true,
			"#recycle/holiday.3gp":           true,
			"#recycle/holiday.mkv.part":      true,
			"#recycle/" + unknownEpisodeID + "/hls/v0/seg-00001.m4s": true,
		} {
			r := newRemoving(t, layout)
			at := filepath.Join(r.pkg[rmRetired], filepath.FromSlash(in))
			librarytest.Write(t, at, []byte(notOurs))
			plan, err := r.svc.PreviewRemoval(ctx, rmRetired)
			if err != nil || says(plan.Kept, at) != stays || (plan.Packages == 0) != stays {
				t.Errorf("%s: PreviewRemoval: %+v, %v; it is to stay: %v", in, plan, err, stays)
			}
			res, err := r.svc.RemoveItem(ctx, rmRetired, true, true, "")
			if err != nil || !res.Deleted || says(res.Errors, at) != stays || there(at) != stays || there(r.folder(rmRetired)) != stays {
				t.Errorf("%s: %+v, %v; it is there: %v", in, res, err, there(at))
			}
		}
	})
}

// Among a series' episodes too such a folder is no episode's.
func TestANasFolderAmongTheEpisodesIsNoEpisode(t *testing.T) {
	r := newRemoving(t, "v2")
	librarytest.Write(t, filepath.Join(r.p.SeriesDir(series), "episodes", "@eaDir", "a.jpg"), []byte("x"))
	res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
	if err != nil || len(res.Errors) != 0 || there(r.p.SeriesDir(series)) {
		t.Errorf("RemoveItem: %+v, %v; the series' folder is there: %v", res, err, there(r.p.SeriesDir(series)))
	}
}

// The folder of a version, an extra or an original the catalog does not have, or
// has of another title, stays and is named before and after, by whatever names what
// lies in it goes; the title's own goes, one removed before too.
func TestARemovalKeepsAPartTheCatalogDoesNotHave(t *testing.T) {
	const id, extra, gone = "7c7c7c7c-0000-4000-8000-000000000001", "7d7d7d7d-0000-4000-8000-000000000001", "7e7e7e7e-0000-4000-8000-000000000001"
	ctx := context.Background()
	for _, target := range []string{rmRetired, series} {
		for _, c := range []struct {
			folder, file string
			stays        bool
		}{
			{"extras/" + id, "hls/master.m3u8", true},
			{"extras/" + id, "extra.json", true},
			{"extras/" + extra + "0", "extra.json", true},
			{"extras/" + rmElsewhere, "hls/master.m3u8", true},
			{"versions/" + id, "version.json", true},
			{"versions/9" + rmElsewhere[1:], "version.json", true}, // another's
			{"sources/" + id, "source.json", true},
			{"sources/s-" + rmElsewhere[:8], "source.json", true}, // another's
			{"extras/" + extra, "extra.json", false},
			{"extras/" + gone, "extra.json", false},
			{"sources/s-", "source.json", false},
			{"events/" + id, "event.json", false},
		} {
			r := newRemoving(t, "v2")
			storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemextras (id, item_id, kind, title, registeredby, removedat)
				VALUES ($1, $3, 'trailer', 'One', 'api', NULL), ($2, $3, 'trailer', 'Two', 'api', now())`, extra, gone, target)
			storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state)
				VALUES ('s-', $1, 'x.mkv', 1, 'removed')`, target)
			dir := r.p.SeriesDir(series)
			if target != series {
				dir = r.itemDir(target)
			}
			named := filepath.Join(dir, filepath.FromSlash(c.folder))
			at := filepath.Join(named, filepath.FromSlash(c.file))
			librarytest.Write(t, at, []byte(notOurs))
			plan, err := r.svc.PreviewRemoval(ctx, target)
			if err != nil || says(plan.Kept, named) != c.stays {
				t.Errorf("%s, %s: PreviewRemoval: %+v, %v; it is to stay: %v", target[:4], c.folder, plan, err, c.stays)
			}
			res, err := r.svc.RemoveItem(ctx, target, true, true, "")
			if err != nil || !res.Deleted || says(res.Errors, named) != c.stays || there(at) != c.stays || there(dir) != c.stays {
				t.Errorf("%s, %s: %+v, %v; it is there: %v", target[:4], c.folder, res, err, there(at))
			}
		}
	}
}

// The preview names another title's folder, and one no worker makes, a season's
// say, by itself, however many files lie beside it.
func TestThePreviewNamesEveryFolderOfAnothers(t *testing.T) {
	r := newRemoving(t, "v2")
	for _, target := range []string{series, rmRetired} {
		dir := r.p.SeriesDir(series)
		if target != series {
			dir = r.itemDir(target)
		}
		for i := range 2 * namedAtMost {
			librarytest.Write(t, filepath.Join(dir, fmt.Sprintf("a loose file %d.mkv", i)), []byte(notOurs))
		}
		var folders []string
		for i := range namedAtMost + 1 {
			folders = append(folders, fmt.Sprintf("seasons/7c7c7c7c-0000-4000-8000-0000000000%02d", i), fmt.Sprintf("Season %d", i),
				fmt.Sprintf("f7f7f7f7-0000-4000-8000-0000000000%02d", i))
		}
		folders = append(folders, rmElsewhere, "seasons/Season 9")
		for i, in := range folders {
			folders[i] = filepath.Join(dir, filepath.FromSlash(in))
			librarytest.Write(t, filepath.Join(folders[i], "item.json"), []byte(notOurs))
		}
		plan, err := r.svc.PreviewRemoval(context.Background(), target)
		if err != nil {
			t.Fatal(err)
		}
		for _, folder := range folders {
			if !says(plan.Kept, folder+" is ") {
				t.Errorf("%s is not named by itself: %q", folder, plan.Kept)
			}
		}
	}
}

// What stays is said once: the preview says as many things as the answer, the same,
// and neither one twice.
func TestWhatStaysIsSaidOnce(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		var files []string
		for _, id := range []string{rmDirect, rmRetired, rmSeasonal} {
			files = append(files, filepath.Join(r.folder(id), "holiday.mkv"), filepath.Join(r.folder(id), unknownEpisodeID, "manifest.json"))
		}
		if layout == "v2" {
			_, unknown := r.unknownEpisode(t, unknownEpisodeID, true)
			files = append(append(files, unknown...), filepath.Join(r.p.SeriesDir(series), "holiday.mkv"),
				filepath.Join(r.p.SeriesDir(series), "Season 3", "holiday.mkv"))
		}
		for _, path := range files {
			librarytest.Write(t, path, []byte(notOurs))
		}
		plan, err := r.svc.PreviewRemoval(ctx, series)
		if err != nil {
			t.Fatal(err)
		}
		res, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if err != nil {
			t.Fatal(err)
		}
		distinct(t, "the preview", plan.Kept)
		distinct(t, "the answer", res.Errors)
		before, after := slices.Sorted(slices.Values(plan.Kept)), slices.Sorted(slices.Values(res.Errors))
		if len(before) == 0 || !slices.Equal(before, after) || plan.Packages != res.PackagesRemoved {
			t.Errorf("the preview says\n%s\nand the answer\n%s", strings.Join(before, "\n"), strings.Join(after, "\n"))
		}
		for _, id := range []string{rmDirect, rmRetired, rmSeasonal} {
			named := 0
			for _, line := range after {
				named += strings.Count(line, "the file "+filepath.Join(r.folder(id), "holiday.mkv"))
			}
			if named != 1 {
				t.Errorf("the file in %s's folder is named %d times", id, named)
			}
		}
		intact(t, files...)
	})
}

// A title whose package stays has not lost its only copy: neither the preview nor
// the answer says so.
func TestAnOnlyCopyThatStaysIsNotSaidToGo(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		at := filepath.Join(r.folder(rmRetired), "holiday.mkv")
		librarytest.Write(t, at, []byte(notOurs))
		plan, err := r.svc.PreviewRemoval(ctx, series)
		if err != nil || len(plan.OnlyCopies) != 1 || says(plan.OnlyCopies, rmRetired[:4]) {
			t.Errorf("PreviewRemoval: %+v, %v; want the other one alone", plan, err)
		}
		res, err := r.svc.RemoveItem(ctx, series, true, true, "")
		if err != nil || !slices.Equal(res.OnlyCopies, plan.OnlyCopies) {
			t.Errorf("RemoveItem: %+v, %v; the preview said %q", res, err, plan.OnlyCopies)
		}
		intact(t, at)
	})
}

// What is no file, a link or a folder stays, by whatever name.
func TestARemovalKeepsWhatIsNoFile(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		at := filepath.Join(r.pkg[rmRetired], ".failed")
		if err := syscall.Mkfifo(at, 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := r.svc.RemoveItem(context.Background(), rmRetired, true, true, "")
		if err != nil || !says(res.Errors, at) || !there(at) {
			t.Errorf("RemoveItem: %+v, %v; it is there: %v", res, err, there(at))
		}
	})
}

// A second copy of an original, which lies where the catalog has it, in a folder
// left aside is none the catalog knows: it stays.
func TestASecondCopyInAFolderLeftAsideStays(t *testing.T) {
	r := newRemoving(t, "v2")
	size, qh1, err := library.QH1(r.original[rmSeasonal])
	if err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, r.st, `UPDATE com_nalet_katalog_itemsources SET sizebytes = $2, qh1 = $3 WHERE item_id = $1`, rmSeasonal, size, qh1)
	dir := r.itemDir(rmSeasonal)
	in := filepath.Join("versions", "78787878-0000-4000-8000-000000000099", "original.mkv")
	librarytest.Write(t, filepath.Join(dir, in), []byte(reads(r.original[rmSeasonal])))
	setAside(t, dir)
	res, err := r.svc.RemoveItem(context.Background(), rmSeasonal, true, true, "")
	if err != nil || res.FilesRemoved != 1 || there(r.original[rmSeasonal]) || !there(filepath.Join(dir, in)) {
		t.Errorf("RemoveItem: %+v, %v; the copy is there: %v", res, err, there(filepath.Join(dir, in)))
	}
}

// A series' folder that is a link out of the library is not followed.
func TestASeriesFolderThatLeadsOutOfTheLibraryStays(t *testing.T) {
	r := newRemoving(t, "v2")
	for _, id := range rmEpisodes {
		if _, err := r.svc.RemoveItem(context.Background(), id, true, true, ""); err != nil {
			t.Fatal(err)
		}
	}
	from, to := r.p.SeriesDir(series), filepath.Join(t.TempDir(), "outside")
	if err := os.RemoveAll(from); err != nil {
		t.Fatal(err)
	}
	librarytest.Write(t, filepath.Join(to, "item.json"), []byte(notOurs))
	link(t, to, from)
	res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
	if err != nil || !res.Deleted || !says(res.Errors, from) || !there(from) {
		t.Errorf("RemoveItem: %+v, %v", res, err)
	}
	intact(t, filepath.Join(to, "item.json"))
}
