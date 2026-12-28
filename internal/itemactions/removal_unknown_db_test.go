package itemactions

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library/librarytest"
	"github.com/zaentrum/katalog-manager/internal/store/storetest"
)

// unknownEpisodeID is an episode the catalog has no record of.
const unknownEpisodeID = "abababab-0000-4000-8000-000000000099"

// notOurs is what a file holds that no removal may take.
const notOurs = "not the catalog's"

// ticks are what a removal can be asked to delete.
var ticks = []struct{ files, packages bool }{{false, false}, {true, false}, {false, true}, {true, true}}

// folder is where the episode id's own folder lies: in the record, or its package
// in the package store.
func (r *removing) folder(id string) string {
	if r.layout == "v2" {
		return r.itemDir(id)
	}
	return r.pkg[id]
}

// unknownEpisode puts the folder of the episode id, which the catalog does not
// have, where the layout has a series' episodes, a package in it and with original
// an original, and answers the folder and its files.
func (r *removing) unknownEpisode(t *testing.T, id string, original bool) (dir string, files []string) {
	t.Helper()
	if r.layout == "v2" {
		dir = r.p.EpisodeDir(series, id)
		version := filepath.Join(dir, "versions", "78787878-0000-4000-8000-000000000099")
		files = []string{filepath.Join(version, "version.json"), filepath.Join(version, "hls", "master.m3u8"), filepath.Join(dir, "item.json")}
		if original {
			files = append(files, filepath.Join(version, "original.mkv"))
		}
	} else {
		dir = packageRoot(r.cfg.PackagesRoot, "episode", id)
		files = []string{filepath.Join(dir, "manifest.json"), filepath.Join(r.cfg.NFSRoot, "A Series", id+".mkv")}
		if original {
			files = append(files, filepath.Join(dir, "original.mkv"))
		}
	}
	for _, path := range files {
		librarytest.Write(t, path, []byte(notOurs))
	}
	return dir, files
}

// intact fails t when one of files is not as it was.
func intact(t *testing.T, files ...string) {
	t.Helper()
	for _, path := range files {
		if reads(path) != notOurs {
			t.Errorf("%s is gone", path)
		}
	}
}

// says reports whether one of lines names path.
func says(lines []string, path string) bool { return strings.Contains(strings.Join(lines, "\n"), path) }

// Removing a series, or a season, leaves the folder of an episode the catalog
// does not know as it is, whatever is asked to go and whether or not an original
// lies in it, and takes the known ones as before. Where the folder would have gone
// the preview names it, and so does the answer.
func TestARemovalKeepsAnEpisodeTheCatalogDoesNotKnow(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, target := range []string{series, rmSeason} {
			for _, original := range []bool{true, false} {
				for _, tick := range ticks {
					t.Run(fmt.Sprintf("%s, original %v, %+v", target[:4], original, tick), func(t *testing.T) {
						r := newRemoving(t, layout)
						dir, files := r.unknownEpisode(t, unknownEpisodeID, original)
						ctx := context.Background()
						inTheWay := layout == "v2" && target == series // it lies in the series' folder alone
						plan, err := r.svc.PreviewRemoval(ctx, target)
						if err != nil || plan.Refused != nil || says(plan.Kept, dir) != inTheWay {
							t.Errorf("PreviewRemoval: %+v, %v; it is to name %s: %v", plan, err, dir, inTheWay)
						}
						if want := map[string]int32{series: 4, rmSeason: 2}[target]; plan.Packages != want {
							t.Errorf("PreviewRemoval: %d packages, want the known episodes' %d", plan.Packages, want)
						}
						intact(t, files...)
						res, err := r.svc.RemoveItem(ctx, target, tick.files, tick.packages, "")
						if err != nil || !res.Deleted {
							t.Fatalf("RemoveItem: %+v, %v", res, err)
						}
						intact(t, files...)
						if want := inTheWay && tick.packages; says(res.Errors, dir) != want || !want && len(res.Errors) != 0 {
							t.Errorf("the answer says %q; it is to name %s: %v", res.Errors, dir, want)
						}
						for _, id := range map[string][]string{series: rmEpisodes, rmSeason: {rmSeasonal, rmSeasonalRetired}}[target] {
							if r.has(t, id) || there(r.folder(id)) == tick.packages {
								t.Errorf("%s: its row is there: %v; its folder: %v", id, r.has(t, id), there(r.folder(id)))
							}
							if p := r.original[id]; p != "" && there(p) == tick.files {
								t.Errorf("the original of %s is there: %v", id, there(p))
							}
						}
						if r.has(t, target) {
							t.Error("the row of what was removed stays")
						}
					})
				}
			}
		}
	})
}

// A series whose folder stays for an unknown episode is removed for good: no
// second removal is asked for or finds it, its record stays beside the episode and
// says whose the folder was, and the list of leftovers names the episode.
func TestASeriesWhoseFolderStaysIsRemovedForGood(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "v2")
	dir, files := r.unknownEpisode(t, unknownEpisodeID, true)
	res, err := r.svc.RemoveItem(ctx, series, true, true, "")
	if err != nil || !res.Deleted || res.ItemsRemoved != 6 || len(res.Errors) != 1 || !strings.Contains(res.Errors[0], r.p.SeriesDir(series)) {
		t.Fatalf("RemoveItem: %+v, %v", res, err)
	}
	if _, err := r.svc.RemoveItem(ctx, series, true, true, ""); !errors.Is(err, ErrUnknownItem) {
		t.Errorf("RemoveItem again: %v", err)
	}
	if !there(filepath.Join(r.p.SeriesDir(series), "item.json")) {
		t.Error("the series' record is gone")
	}
	page, err := r.svc.Leftovers(ctx, series, 10, 0)
	if err != nil || len(page.Rows) != 1 || page.Rows[0].State != leftUnknown || page.Rows[0].Detail == nil || !strings.Contains(*page.Rows[0].Detail, dir) {
		t.Errorf("Leftovers: %+v, %v", page, err)
	}
	if out, err := r.svc.RemoveLeftovers(ctx, series); err != nil || out.Removed != 0 {
		t.Errorf("RemoveLeftovers: %+v, %v", out, err)
	}
	intact(t, files...)
}

// The folder of an episode that was removed before, its package kept then, is
// none of what a removal of its series takes.
func TestASeriesRemovalKeepsAnEpisodeRemovedBefore(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "v2")
	if _, err := r.svc.RemoveItem(ctx, rmDirect, false, false, ""); err != nil {
		t.Fatal(err)
	}
	plan, err := r.svc.PreviewRemoval(ctx, series)
	if err != nil || !says(plan.Kept, r.itemDir(rmDirect)) {
		t.Errorf("PreviewRemoval: %+v, %v", plan, err)
	}
	res, err := r.svc.RemoveItem(ctx, series, true, true, "")
	if err != nil || !says(res.Errors, r.itemDir(rmDirect)) || !there(r.pkg[rmDirect]) {
		t.Errorf("RemoveItem: %+v, %v; the package is there: %v", res, err, there(r.pkg[rmDirect]))
	}
}

// What lies in a title's own folder and is not known to be the title's stays, with
// the folders above it: the folder of another id, by whatever name, a file by a
// name no worker gives, a version's stray original, and a link.
func TestARemovalKeepsWhatIsNotTheTitlesInItsFolder(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		// each with what of its path is named: a folder of another's by itself
		for name, c := range map[string]struct{ named, in string }{
			"another id's folder":       {unknownEpisodeID, "original.mkv"},
			"another id's package":      {unknownEpisodeID, "manifest.json"},
			"an episode in an episode":  {"episodes/" + unknownEpisodeID, "item.json"},
			"episodes of no series":     {"episodes/notes/item.json", ""},
			"a file by another name":    {"holiday.mkv", ""},
			"a version's stray":         {"versions/78787878-0000-4000-8000-000000000099", "original.mkv"},
			"a file among the segments": {"hls/v0/holiday.mkv", ""},
		} {
			for _, tick := range ticks {
				t.Run(fmt.Sprintf("%s, %+v", name, tick), func(t *testing.T) {
					ctx := context.Background()
					r := newRemoving(t, layout)
					named := filepath.Join(r.folder(rmRetired), filepath.FromSlash(c.named))
					at := filepath.Join(named, c.in)
					librarytest.Write(t, at, []byte(notOurs))
					plan, err := r.svc.PreviewRemoval(ctx, rmRetired)
					if err != nil || !says(plan.Kept, named) || plan.Packages != 0 {
						t.Errorf("PreviewRemoval: %+v, %v; want %s named, no package", plan, err, named)
					}
					res, err := r.svc.RemoveItem(ctx, rmRetired, tick.files, tick.packages, "")
					if err != nil || !res.Deleted || r.has(t, rmRetired) || tick.packages && !says(res.Errors, named) {
						t.Errorf("RemoveItem: %+v, %v", res, err)
					}
					intact(t, at)
				})
			}
		}
	})
}

// The folder of another id in a film's folder stays, an original or a package in
// it, whatever the film's removal is asked to delete; without it the film's folder
// goes.
func TestAFilmsRemovalKeepsTheFolderOfAnotherIdInIts(t *testing.T) {
	const film = "f2f2f2f2-0000-4000-8000-000000000020"
	both(t, func(t *testing.T, layout string) {
		for _, in := range []string{"", unknownEpisodeID + "/original.mkv", unknownEpisodeID + "/manifest.json"} {
			for _, tick := range ticks {
				ctx := context.Background()
				r := newRemoving(t, layout)
				dir := packageRoot(r.cfg.PackagesRoot, "movie", film)
				if layout == "v2" {
					_, r.pkg[film] = r.title(t, film, "movie", "", true)
					dir = r.p.MovieDir(film)
				} else {
					storetest.AddItem(t, r.st, film, "movie", "A Film", "")
					librarytest.Write(t, filepath.Join(dir, "manifest.json"), []byte("{}"))
				}
				at, named := filepath.Join(dir, filepath.FromSlash(in)), filepath.Join(dir, unknownEpisodeID)
				if in != "" {
					librarytest.Write(t, at, []byte(notOurs))
				}
				plan, err := r.svc.PreviewRemoval(ctx, film)
				if err != nil || says(plan.Kept, named) != (in != "") {
					t.Errorf("%q: PreviewRemoval: %+v, %v", in, plan, err)
				}
				res, err := r.svc.RemoveItem(ctx, film, tick.files, tick.packages, "")
				if err != nil || !res.Deleted || says(res.Errors, named) != (in != "" && tick.packages) {
					t.Errorf("%q, %+v: RemoveItem: %+v, %v", in, tick, res, err)
				}
				if in != "" {
					intact(t, at)
				} else if there(dir) == tick.packages {
					t.Errorf("%+v: the film's folder is there: %v", tick, there(dir))
				}
			}
		}
	})
}

// A link in a title's folder, or in its place, is neither followed nor deleted,
// and what it leads to is untouched.
func TestARemovalFollowsNoLinkInATitlesFolder(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		target string
		// moves is the folder that goes elsewhere, a link in its place.
		moves func(r *removing) string
	}{
		"the series' folder": {series, func(r *removing) string { return r.p.SeriesDir(series) }},
		"its episodes":       {series, func(r *removing) string { return filepath.Join(r.p.SeriesDir(series), "episodes") }},
		"an unknown episode": {series, func(r *removing) string { return r.p.EpisodeDir(series, unknownEpisodeID) }},
		"a version's folder": {rmRetired, func(r *removing) string { return r.pkg[rmRetired] }},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRemoving(t, "v2")
			dir, files := r.unknownEpisode(t, unknownEpisodeID, true)
			from, to := c.moves(r), filepath.Join(r.p.Root, "elsewhere")
			inIt := filepath.Join(from, "holiday.mkv")
			librarytest.Write(t, inIt, []byte(notOurs))
			if err := os.Rename(from, to); err != nil {
				t.Fatal(err)
			}
			link(t, to, from)
			plan, err := r.svc.PreviewRemoval(ctx, c.target)
			if err != nil || !says(plan.Kept, from) {
				t.Errorf("PreviewRemoval: %+v, %v; want %s named", plan, err, from)
			}
			res, err := r.svc.RemoveItem(ctx, c.target, true, true, "")
			if err != nil || !says(res.Errors, from) {
				t.Errorf("RemoveItem: %+v, %v; want %s named", res, err, from)
			}
			if fi, err := os.Lstat(from); err != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Errorf("the link is gone: %v", err)
			}
			intact(t, append(files, inIt)...)
			_ = dir
		})
	}
}

// A link in the place of a title's folder that leads nowhere is named and stays
// too.
func TestALinkThatLeadsNowhereIsNamed(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "v2")
	dir := r.itemDir(rmRetired)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	link(t, filepath.Join(r.p.Root, "nowhere"), dir)
	plan, err := r.svc.PreviewRemoval(ctx, rmRetired)
	if err != nil || !says(plan.Kept, dir) {
		t.Errorf("PreviewRemoval: %+v, %v", plan, err)
	}
	res, err := r.svc.RemoveItem(ctx, rmRetired, true, true, "")
	if _, gone := os.Lstat(dir); err != nil || !res.Deleted || !says(res.Errors, dir) || gone != nil {
		t.Errorf("RemoveItem: %+v, %v; the link: %v", res, err, gone)
	}
}

// The preview counts no folder that stays for one in it: a series' for a file in
// the folder of an episode of its own.
func TestThePreviewCountsNoFolderAroundOneThatStays(t *testing.T) {
	ctx := context.Background()
	r := newRemoving(t, "v2")
	at := filepath.Join(r.itemDir(rmRetired), "holiday.mkv")
	librarytest.Write(t, at, []byte(notOurs))
	plan, err := r.svc.PreviewRemoval(ctx, series)
	if err != nil || plan.Packages != 3 || !says(plan.Kept, at) {
		t.Errorf("PreviewRemoval: %+v, %v; want the 3 other episodes' packages", plan, err)
	}
	res, err := r.svc.RemoveItem(ctx, series, true, true, "")
	if err != nil || res.PackagesRemoved != plan.Packages || !says(res.Errors, at) {
		t.Errorf("RemoveItem: %+v, %v; the preview counted %d", res, err, plan.Packages)
	}
	intact(t, at)
}

// What cannot be read stays, and is named: neither the preview nor the removal of
// the known titles fails for it.
func TestARemovalKeepsWhatItCannotRead(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root may read anything")
	}
	ctx := context.Background()
	for name, c := range map[string]struct {
		target string
		locked func(r *removing) string
	}{
		"an episode's folder in it": {rmRetired, func(r *removing) string { return r.pkg[rmRetired] }},
		"a folder beside the episodes": {series, func(r *removing) string {
			return filepath.Join(r.p.SeriesDir(series), "sources")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRemoving(t, "v2")
			dir := c.locked(r)
			at := filepath.Join(dir, "holiday.mkv")
			librarytest.Write(t, at, []byte(notOurs))
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			free := func() { _ = os.Chmod(dir, 0o755) }
			t.Cleanup(free)
			plan, err := r.svc.PreviewRemoval(ctx, c.target)
			if err != nil || !says(plan.Kept, dir) {
				t.Errorf("PreviewRemoval: %+v, %v; want %s named", plan, err, dir)
			}
			res, err := r.svc.RemoveItem(ctx, c.target, true, true, "")
			if err != nil || !res.Deleted || !says(res.Errors, dir) || r.has(t, c.target) {
				t.Errorf("RemoveItem: %+v, %v; want %s named", res, err, dir)
			}
			free()
			intact(t, at)
		})
	}
}

// The preview names every folder of an episode the catalog does not know, however
// many there are and whatever else stays.
func TestThePreviewNamesEveryUnknownEpisode(t *testing.T) {
	r := newRemoving(t, "v2")
	var dirs []string
	for i := range 2*namedAtMost + 1 {
		dir, _ := r.unknownEpisode(t, fmt.Sprintf("abababab-0000-4000-8000-0000000001%02d", i), i%2 == 0)
		dirs = append(dirs, dir)
	}
	r.share(t, rmElsewhere, r.original[rmDirect])
	plan, err := r.svc.PreviewRemoval(context.Background(), series)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range append(dirs, r.original[rmDirect]) {
		if !says(plan.Kept, dir) {
			t.Errorf("%s is not named: %q", dir, plan.Kept)
		}
	}
}

// A file of the title in its folder that the catalog has by another name than a
// worker's goes with the files, and stays without them.
func TestAFileTheCatalogHasInATitlesFolderIsTheTitles(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		for _, files := range []bool{true, false} {
			r := newRemoving(t, layout)
			at := filepath.Join(r.folder(rmRetired), "holiday.mkv")
			librarytest.Write(t, at, []byte(notOurs))
			storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, kind)
				VALUES ('known', $1, $2, false, 'primary')`, rmRetired, at)
			res, err := r.svc.RemoveItem(context.Background(), rmRetired, files, true, "")
			if err != nil || there(at) == files || files != (len(res.Errors) == 0) {
				t.Errorf("files %v: %+v, %v; it is there: %v", files, res, err, there(at))
			}
		}
	})
}

// What the packager leaves in the folder it builds a version in, by the names its
// code gives, goes with the title; any other file there keeps the folder.
func TestTheFolderAVersionIsBuiltInGoesWithItsTitle(t *testing.T) {
	const vid = "77777777-0000-4000-8000-000000000077"
	for _, c := range []struct {
		file  string
		stays bool
	}{
		{".packaging", false}, {".packaging.tmp", false}, {".original", false}, {"source/source.json", false},
		{"version/version.json", false}, {"version/hls/master.m3u8", false}, {"extra/extra.json", false},
		{"version/original.mkv", true}, {"holiday.mkv", true}, {"source/holiday.mkv", true}, {"another/version.json", true},
		// and a folder of a run that ended, put aside
		{"version.ended/version.json", false}, {"version.ended/hls/master.m3u8", false}, {"source.ended/source.json", false},
		{"extra.ended/extra.json", false}, {"version.ended/original.mkv", true}, {"source.ended/holiday.mkv", true},
		{"extra.ended/holiday.mkv", true},
	} {
		r := newRemoving(t, "v2")
		storetest.Exec(t, r.st, `INSERT INTO com_nalet_katalog_itemversions (id, item_id, sourceids, state)
			VALUES ($1, $2, ARRAY['s'], 'building')`, vid, rmRetired)
		at := filepath.Join(r.p.StagingDir(vid), filepath.FromSlash(c.file))
		librarytest.Write(t, at, []byte("{}"))
		res, err := r.svc.RemoveItem(context.Background(), rmRetired, true, true, "")
		named := strings.TrimSuffix(at, "/version.json") // a folder no worker makes is named by itself
		if err != nil || there(r.p.StagingDir(vid)) != c.stays || says(res.Errors, named) != c.stays {
			t.Errorf("%s: %+v, %v; the folder is there: %v, want %v", c.file, res, err, there(r.p.StagingDir(vid)), c.stays)
		}
	}
}

// What comes into a folder between the look at it and its deletion, a file or the
// folder of an episode, keeps it, in its place, and is named; and what is made in
// its place while it is aside is not written over.
func TestWhatComesBetweenTheLookAndTheDeletionStays(t *testing.T) {
	ctx := context.Background()
	both(t, func(t *testing.T, layout string) {
		for _, c := range []struct {
			target, in string
		}{
			{rmRetired, "holiday.mkv"},
			{rmRetired, unknownEpisodeID + "/manifest.json"},
			{series, "holiday.mkv"},
			{series, "episodes/" + unknownEpisodeID + "/item.json"},
			{series, "episodes/" + unknownEpisodeID + "/versions/v/original.mkv"},
		} {
			if c.target == series && layout != "v2" {
				continue // no folder of a series'
			}
			for _, files := range []bool{true, false} {
				for _, taken := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s, %s, files %v, its place taken %v", c.target[:4], c.in, files, taken), func(t *testing.T) {
						r := newRemoving(t, layout)
						dir := r.pkg[c.target]
						if layout == "v2" {
							dir = r.itemDir(c.target)
						}
						if c.target == series {
							dir = r.p.SeriesDir(series)
						}
						moved := 0
						seams(t, func() {}, func(aside string) {
							if aside != asideOf(dir) {
								return
							}
							moved++
							librarytest.Write(t, filepath.Join(aside, filepath.FromSlash(c.in)), []byte(notOurs))
							if taken {
								librarytest.Write(t, filepath.Join(dir, "new.mkv"), []byte(notOurs))
							}
						})
						res, err := r.svc.RemoveItem(ctx, c.target, files, true, "")
						lies := dir
						if taken {
							lies = asideOf(dir)
							intact(t, filepath.Join(dir, "new.mkv"))
						}
						intact(t, filepath.Join(lies, filepath.FromSlash(c.in)))
						if moved != 1 || !taken && (err != nil || !res.Deleted || !says(res.Errors, dir) || there(asideOf(dir))) {
							t.Errorf("RemoveItem: %+v, %v; moved aside %d times", res, err, moved)
						}
						if want := map[string]int32{series: 4}[c.target]; !taken && res.PackagesRemoved != want {
							t.Errorf("RemoveItem: %d packages, want %d: what stays is not counted", res.PackagesRemoved, want)
						}
						if taken { // it stops there, and names what is unknown where it lies now
							named := c.in
							if before, _, ok := strings.Cut(c.in, unknownEpisodeID); ok {
								named = before + unknownEpisodeID
							}
							refusal(t, err, codeRemovalUnfinished, "could not go back", filepath.Join(lies, filepath.FromSlash(named)))
						}
					})
				}
			}
		}
	})
}

// The folder of an episode the removal takes, which a worker writes again before
// the series' folder goes, goes with it.
func TestAnEpisodesFolderWrittenAgainGoesWithItsSeries(t *testing.T) {
	r := newRemoving(t, "v2")
	episode := r.itemDir(rmDirect)
	seams(t, func() {}, func(aside string) {
		if aside == asideOf(episode) {
			librarytest.Write(t, filepath.Join(r.pkg[rmDirect], "hls", "master.m3u8"), []byte("x"))
		}
	})
	res, err := r.svc.RemoveItem(context.Background(), series, true, true, "")
	if err != nil || !res.Deleted || len(res.Errors) != 0 || there(r.p.SeriesDir(series)) {
		t.Errorf("RemoveItem: %+v, %v; the series' folder is there: %v", res, err, there(r.p.SeriesDir(series)))
	}
}

// A preview and a removal of titles with nothing unknown in their folders say
// nothing stays.
func TestNothingUnknownNothingKept(t *testing.T) {
	both(t, func(t *testing.T, layout string) {
		r := newRemoving(t, layout)
		var plan graph.RemovalPreview
		plan, err := r.svc.PreviewRemoval(context.Background(), series)
		if err != nil || len(plan.Kept) != 0 {
			t.Errorf("PreviewRemoval: %+v, %v", plan, err)
		}
	})
}
