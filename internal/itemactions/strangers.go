package itemactions

import (
	"context"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What in a title's folder is the title's (owned), and so goes with it. Anything
// else (strangers) keeps the folder, and is named.

// owned says what in a folder of a title is the title's.
type owned struct {
	// layout says by which names the workers and the catalog write there
	// (notAWorkers).
	layout folderLayout
	// episodes are the ids whose folders in episodes/ go with it, nil for a
	// folder that is no series': nothing in an episodes/ there is the title's.
	episodes map[string]bool
	// known are the files the catalog has of the title, by their path in the
	// folder.
	known map[string]bool
}

// ownedIn is what in the folder dir is the title's of f.
func (r *removal) ownedIn(f *footprint, dir spot) owned {
	o := owned{layout: r.s.layoutOf(dir.path), known: map[string]bool{}}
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

// anotherEpisode reports whether rel is a folder in a series' episodes/ of an
// id that does not go with the series.
func (o owned) anotherEpisode(rel string) bool {
	in, name := path.Split(rel)
	if o.episodes == nil || in != "episodes/" {
		return false
	}
	id, _ := asideName(name)
	return !o.episodes[id]
}

// has reports whether the file at rel, a slash path in the folder, is the
// title's: the catalog has it, or a worker gives a file that name there.
func (o owned) has(rel string) bool {
	if in, ok := strings.CutPrefix(rel, "episodes/"); ok {
		name, _, inside := strings.Cut(in, "/")
		if o.episodes == nil || inside && o.anotherEpisode("episodes/"+name) {
			return false
		}
	}
	return o.known[rel] || !notAWorkers(o.layout, rel)
}

// strangers are what lies in a folder of a title and is not the title's, by the
// path in the folder ("" for the folder itself).
type strangers struct {
	// episodes are the folders of others' episodes in a series' folder.
	episodes []string
	// files may be originals, links are not followed, whatever they lead to, and
	// unread could not be read. Of each the first few are held, and all counted.
	files, links, unread    []string
	nFiles, nLinks, nUnread int
}

func (s strangers) none() bool {
	return len(s.episodes) == 0 && s.nFiles == 0 && s.nLinks == 0 && s.nUnread == 0
}

// strangersIn looks through the folder dir, which goes with a title that has o
// in it. but are the files and the folders in it, by where they are, that are
// asked for by themselves.
func (o owned) strangersIn(dir string, but map[string]bool) strangers {
	var out strangers
	note := func(at *[]string, n *int, rel string) {
		if *n++; len(*at) < namedAtMost {
			*at = append(*at, rel)
		}
	}
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(dir, p)
		if rel = filepath.ToSlash(rel); rel == "." {
			rel = ""
		}
		switch {
		case err != nil && notThere(err):
		case err != nil || relErr != nil:
			note(&out.unread, &out.nUnread, rel)
		case but[p]:
			if d.IsDir() {
				return fs.SkipDir
			}
		case d.IsDir():
			if o.anotherEpisode(rel) {
				out.episodes = append(out.episodes, rel)
				return fs.SkipDir
			}
		case d.Type()&fs.ModeSymlink != 0:
			note(&out.links, &out.nLinks, rel)
		case !d.Type().IsRegular() || !o.has(rel):
			note(&out.files, &out.nFiles, rel)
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
// other episode's folder by itself, but for that of the item by, which is said
// already, and the rest together. The path of each is under shown, where it lies.
func (s strangers) notes(ctx context.Context, q library.Querier, at, shown, by string) ([]note, error) {
	ids := make([]string, len(s.episodes))
	for i, rel := range s.episodes {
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
	for i, rel := range s.episodes {
		dir := filepath.Join(shown, filepath.FromSlash(rel))
		switch {
		case ids[i] == by:
		case present[ids[i]]:
			out = append(out, note{path: dir, text: fmt.Sprintf("package: %s is the folder of item %s, which is not removed: it stays, and %s "+
				"with it", dir, ids[i], at), stranger: true})
		default:
			out = append(out, note{path: dir, text: fmt.Sprintf("package: %s is the folder of an episode the catalog does not have: it stays, "+
				"and %s with it", dir, at), stranger: true})
		}
	}
	if why := s.why(shown); why != "" {
		out = append(out, note{path: shown, text: "package: " + why, stranger: true})
	}
	return out, nil
}

// knownFiles are the paths the catalog has of the item id that lie in its
// packages' folders and go with them: its subtitles', and with files all its
// files'.
func (r *removal) knownFiles(ctx context.Context, q library.Querier, id string, files bool) (map[string]bool, error) {
	out := map[string]bool{}
	for _, c := range slices.Clone(r.fileTables) {
		if !files && c.table != "com_nalet_katalog_subtitleassets" {
			continue
		}
		rows, err := q.Query(ctx, `SELECT t.`+c.column+` FROM `+c.table+` t WHERE t.item_id = $1 AND t.`+c.column+` IS NOT NULL`+c.where, id)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var at string
			if err := rows.Scan(&at); err != nil {
				rows.Close()
				return nil, err
			}
			out[filepath.Clean(at)] = true
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
