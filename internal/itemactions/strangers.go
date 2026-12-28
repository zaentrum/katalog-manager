package itemactions

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What in a title's folder is the title's (owned), and so goes with it. Anything
// else (strangers) keeps the folder, and is named.

// owned says what in a folder of a title is the title's.
type owned struct {
	// layout says by which names the workers and the catalog write there
	// (notAWorkers).
	layout folderLayout
	// id is the title's.
	id string
	// episodes are the ids whose folders in episodes/ go with it, nil for a
	// folder that is no series': nothing in an episodes/ there is the title's.
	episodes map[string]bool
	// parts are the versions, the extras and the originals the catalog has of the
	// removal's titles (partOf).
	parts map[string]bool
	// known are the files the catalog has of the title, by their path in the
	// folder.
	known map[string]bool
}

// partFolders are the folders of a title's in the record in which each of its
// versions, its extras and its originals has a folder named by its id, with the
// table of those the catalog has and what one is called.
var partFolders = map[string]struct{ table, called string }{
	"versions": {"com_nalet_katalog_itemversions", "a version"},
	"extras":   {"com_nalet_katalog_itemextras", "an extra"},
	"sources":  {"com_nalet_katalog_itemsources", "an original"},
}

// partOf is how owned.parts names the folder name in the folder in, one of
// partFolders, of the title id.
func partOf(id, in, name string) string { return id + "/" + in + "/" + name }

// ownedIn is what in the folder dir is the title's of f.
func (r *removal) ownedIn(f *footprint, dir spot) owned {
	o := owned{layout: r.s.layoutOf(dir.path), id: f.id, parts: r.parts, known: map[string]bool{}}
	if o.layout == recordLayout {
		o.episodes = f.episodes
	}
	for file := range f.known {
		if in, ok := strings.CutPrefix(file, dir.path+string(filepath.Separator)); ok {
			o.known[filepath.ToSlash(in)] = true
		}
	}
	return o
}

// inEpisode splits rel, a path in the folder, into the episode whose folder in a
// series' it lies in and the path in that; "" and rel itself for any other.
func (o owned) inEpisode(rel string) (id, in string) {
	if rest, ok := strings.CutPrefix(rel, "episodes/"); ok && o.episodes != nil {
		if id, in, inside := strings.Cut(rest, "/"); inside {
			return id, in
		}
	}
	return "", rel
}

// anothers reports whether the folder at rel is another's whatever lies in it: of
// an episode that does not go with the series, of a version, an extra or an
// original the catalog does not have of the title, or of any other id.
func (o owned) anothers(rel string) bool {
	if slices.ContainsFunc(strings.Split(rel, "/"), library.IsArtefact) {
		return false
	}
	title, in := o.inEpisode(rel)
	if title == "" {
		title = o.id
	}
	above, name := path.Split(in)
	above = strings.TrimSuffix(above, "/")
	if o.layout == recordLayout {
		if above == "episodes" && o.episodes != nil {
			return !o.episodes[name]
		}
		if _, is := partFolders[above]; is {
			return !o.parts[partOf(title, above, replacedName.ReplaceAllString(name, ""))]
		}
		if above == "events" {
			return false // the catalog's, by names of its own
		}
	}
	name, _ = asideName(name)
	return library.ValidID(name)
}

// workersFolders are the folders the workers and the catalog make in one of a
// title's, whatever its layout.
var workersFolders = []string{"episodes", "events", "extras", "metadata", "sources", "versions", // the record's
	"hls", "subs", "trickplay", ".next", // a package's
	"first", "again", // a handoff's
	"version", "extra", "source", // the staging's,
	"version" + library.StagedEnded, "extra" + library.StagedEnded, "source" + library.StagedEnded} // and put aside

// around is the folder no worker makes, a season's say, that what lies at rel is
// in, "" when it is in none: such a one is named by itself.
func (o owned) around(rel string) string {
	_, in := o.inEpisode(rel)
	parts, n := strings.Split(in, "/"), 1
	if parts[0] == "seasons" {
		n = 2
	}
	if len(parts) <= n || slices.Contains(workersFolders, replacedName.ReplaceAllString(parts[0], "")) || library.IsArtefact(parts[0]) {
		return ""
	}
	return strings.TrimSuffix(rel, in) + strings.Join(parts[:n], "/")
}

// has reports whether the file at rel, a slash path in the folder, is the
// title's: the catalog has it, or a worker gives a file that name there.
func (o owned) has(rel string) bool {
	if o.known[rel] {
		return true
	}
	if o.episodes == nil && strings.HasPrefix(rel, "episodes/") {
		return false
	}
	return !notAWorkers(o.layout, rel)
}

// strangers are what lies in a folder of a title and is not the title's, by the
// path in the folder ("" for the folder itself).
type strangers struct {
	// folders are those of others (anothers, around).
	folders []string
	// files may be originals, links are not followed, whatever they lead to, and
	// unread could not be read. Of each the first few are held, and all counted.
	files, links, unread    []string
	nFiles, nLinks, nUnread int
}

func (s strangers) none() bool {
	return len(s.folders) == 0 && s.nFiles == 0 && s.nLinks == 0 && s.nUnread == 0
}

// strangersIn looks through the folder dir, which goes with a title that has o
// in it. but are the files and the folders in it, by where they are, that are
// asked for by themselves.
func (o owned) strangersIn(dir string, but map[string]bool) strangers {
	var out strangers
	note := func(at *[]string, n *int, rel string, d fs.DirEntry) {
		in := rel
		if d != nil && d.IsDir() {
			in += "/"
		}
		if folder := o.around(in); folder != "" {
			if !slices.Contains(out.folders, folder) {
				out.folders = append(out.folders, folder)
			}
			return
		}
		if *n++; len(*at) < namedAtMost {
			*at = append(*at, rel)
		}
	}
	_ = storage.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(dir, p)
		if rel = filepath.ToSlash(rel); rel == "." {
			rel = ""
		}
		switch {
		case err != nil && notThere(err):
		case err != nil || relErr != nil:
			note(&out.unread, &out.nUnread, rel, d)
		case but[p]:
			if d.IsDir() {
				return fs.SkipDir
			}
		case d.IsDir():
			if rel != "" && o.anothers(rel) {
				out.folders = append(out.folders, rel)
				return fs.SkipDir
			}
		case d.Type()&fs.ModeSymlink != 0:
			note(&out.links, &out.nLinks, rel, d)
		case !d.Type().IsRegular() || !o.has(rel):
			note(&out.files, &out.nFiles, rel, d)
		}
		return nil
	})
	return out
}

// why says why the folder at stays, for its files, links and what could not be
// read of it, "" when there is none of these.
func (s strangers) why(at string) string {
	named := func(rels []string, n int) string {
		paths := make([]string, len(rels))
		for i, rel := range rels {
			paths[i] = filepath.Join(at, filepath.FromSlash(rel))
		}
		said := strings.Join(paths, ", ")
		if more := n - len(rels); more > 0 {
			said += fmt.Sprintf(" and %d more", more)
		}
		return said
	}
	var said []string
	switch {
	case s.nFiles == 1:
		said = append(said, fmt.Sprintf("the file %s may be an original", named(s.files, 1)))
	case s.nFiles > 1:
		said = append(said, fmt.Sprintf("the files %s may be originals", named(s.files, s.nFiles)))
	}
	if s.nLinks > 0 {
		said = append(said, fmt.Sprintf("no link is followed or deleted: %s", named(s.links, s.nLinks)))
	}
	if s.nUnread > 0 {
		said = append(said, fmt.Sprintf("%s could not be read, and may hold an original", named(s.unread, s.nUnread)))
	}
	if len(said) == 0 {
		return ""
	}
	return strings.Join(said, "; ") + ": " + at + " stays"
}

// notes name what in the folder at, which stays for it, is not the title's: each
// other folder by itself, but for that of the item by, which is said already, and
// the rest together. The path of each is under shown, where it lies.
func (s strangers) notes(ctx context.Context, q library.Querier, at, shown, by string) ([]note, error) {
	ids := make([]string, len(s.folders))
	for i, rel := range s.folders {
		ids[i], _ = asideName(path.Base(rel))
	}
	var present map[string]bool
	if len(ids) > 0 {
		var err error
		if present, err = store.PresentIDs(ctx, q, ids); err != nil {
			return nil, err
		}
	}
	var out []note
	for i, rel := range s.folders {
		dir := filepath.Join(shown, filepath.FromSlash(rel))
		above := path.Base(path.Dir(rel))
		part, isPart := partFolders[above]
		var whose string
		switch {
		case isPart:
			whose = "the folder of " + part.called + " the catalog does not have of the title"
		case ids[i] == by:
			continue
		case present[ids[i]]:
			whose = "the folder of item " + ids[i] + ", which is not removed"
		case above == "episodes":
			whose = "the folder of an episode the catalog does not have"
		case library.ValidID(ids[i]):
			whose = "the folder of an id the catalog does not have"
		default:
			whose = "a folder that is not known to be the title's"
		}
		out = append(out, note{path: dir, text: fmt.Sprintf("package: %s is %s: it stays, and %s with it", dir, whose, at), stranger: true})
	}
	if why := s.why(shown); why != "" {
		out = append(out, note{path: shown, text: "package: " + why, stranger: true})
	}
	return out, nil
}

// partsOf notes in r.parts the versions, the extras and the originals the catalog
// has of the item id, those gone among them.
func (r *removal) partsOf(ctx context.Context, q library.Querier, id string) error {
	for in, part := range partFolders {
		if !slices.ContainsFunc(r.fileTables, func(c fileColumn) bool { return c.table == part.table }) {
			continue
		}
		rows, err := q.Query(ctx, `SELECT id FROM `+part.table+` WHERE item_id = $1`, id)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, name := range ids {
			r.parts[partOf(id, in, name)] = true
		}
	}
	return nil
}

// knownFiles are the paths the catalog has of the item id that lie in its
// packages' folders and go with them: its subtitles', and with files all its
// files'.
func (r *removal) knownFiles(ctx context.Context, q library.Querier, id string, files bool) (map[string]bool, error) {
	out := map[string]bool{}
	for _, c := range r.fileTables {
		if !files && c.table != "com_nalet_katalog_subtitleassets" {
			continue
		}
		rows, err := q.Query(ctx, `SELECT t.`+c.column+` FROM `+c.table+` t WHERE t.item_id = $1 AND t.`+c.column+` IS NOT NULL`+c.where, id)
		if err != nil {
			return nil, err
		}
		paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		for _, at := range paths {
			out[filepath.Clean(at)] = true
		}
	}
	return out, nil
}
