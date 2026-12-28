package itemactions

import (
	"context"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/graph"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a removal leaves behind: a transcoder or a packager at work on a title
// when it was removed writes its handoff or its package afterwards. Listed are
// the folders named by the id of a title or an extra the catalog has no more;
// an admin removes those of one id, as a removal removes a package folder
// (removePackage). Nothing is deleted by itself.

// codeTitleStands refuses to remove leftovers of an id the catalog has.
const codeTitleStands = "TITLE_STANDS"

// The kinds of a leftover.
const (
	leftHandoff = "HANDOFF"
	leftPackage = "PACKAGE"
)

// The states of a leftover: the first that holds. Only one REMOVABLE is deleted.
const (
	leftLink       = "LINK"
	leftUnreadable = "UNREADABLE"
	leftUnknown    = "UNKNOWN"
	leftInUse      = "IN_USE"
	leftOriginal   = "ORIGINAL"
	leftRestorable = "RESTORABLE"
	leftKept       = "KEPT"
	leftWritten    = "WRITTEN"
	leftRemovable  = "REMOVABLE"
)

// leftoversJudged is called once a removal of leftovers has judged them. A test
// stands in for it.
var leftoversJudged = func() {}

// clocksMayDiffer is how far the storage's clock may be off the database's:
// what was written within it of a removal counts as written before it.
const clocksMayDiffer = 10 * time.Minute

// How many leftovers a page has.
const (
	leftoversDefault = 50
	leftoversAtMost  = 200
)

// leftPlace is a folder whose entries are folders named by ids.
type leftPlace struct {
	// base is the folder looked in, root the configured folder it lies in,
	// below which no link is followed, and stop where pruning the folders a
	// deletion leaves empty ends.
	base, root, stop, kind string
	// shards says that its entries lie in folders of the ids' first two
	// characters, inbox that one of them may be named extra-<id>, and replaced
	// that one may be <id>.old-<stamp>, a package replaced and kept for a while.
	// record says that they are titles' folders in the record, and series that
	// they are series', whose episodes' are looked at too while the series
	// stands.
	shards, inbox, replaced, record, series bool
}

// layout is what the folders of p are.
func (p leftPlace) layout() folderLayout {
	switch {
	case p.kind == leftHandoff:
		return handoffLayout
	case p.record:
		return recordLayout
	}
	return storeLayout
}

// leftFolder is a folder on disk named by an id.
type leftFolder struct {
	place    leftPlace
	id, path string
}

// packageCategories are the folders of the package store that hold packages:
// those the packager puts them in, and items, where the catalog looks for one
// of another type.
var packageCategories = []string{"movies", "shows", "music", "items", "other", "extras"}

// leftPlaces are the folders looked in with the layout v2 says.
func (s *Service) leftPlaces(v2 bool) []leftPlace {
	var out []leftPlace
	seen := map[string]bool{}
	add := func(p leftPlace) {
		if p.root != "" && filepath.IsAbs(p.root) && p.root != "/" && !seen[p.base] {
			seen[p.base] = true
			out = append(out, p)
		}
	}
	if store := s.cfg.PackagesRoot; store != "" {
		store = filepath.Clean(store)
		add(leftPlace{base: filepath.Join(store, "_inbox"), root: store, stop: store, kind: leftHandoff, inbox: true})
		for _, c := range packageCategories {
			add(leftPlace{base: filepath.Join(store, c), root: store, stop: store, kind: leftPackage, shards: true, replaced: true})
		}
	}
	if v2 {
		for _, p := range library.PathsOf(s.cfg).Storages() {
			add(leftPlace{base: p.InboxTop(), root: p.Work, stop: p.InboxTop(), kind: leftHandoff, inbox: true})
			for _, base := range []string{p.MoviesTop(), p.SeriesTop()} {
				add(leftPlace{base: base, root: p.Root, stop: base, kind: leftPackage, shards: true, record: true, series: base == p.SeriesTop()})
			}
		}
	}
	return out
}

// idOf is the id the entry name of p is named by.
func (p leftPlace) idOf(name string) string {
	for in, aside := asideName(name); aside; in, aside = asideName(name) {
		name = in // left aside by a removal that was cut off
	}
	if p.replaced {
		name, _, _ = strings.Cut(name, ".old-")
	}
	if p.inbox {
		name = strings.TrimPrefix(name, "extra-")
	}
	return name
}

// entries are the folders, and the links, in dir; hidden names but for a
// folder left aside are none. A dir that is not there has none, and one that
// cannot be read is said in unread.
func entries(dir string, unread *[]string) []string {
	all, err := storage.ReadDir(dir)
	if err != nil {
		if !notThere(err) {
			*unread = append(*unread, dir)
		}
		return nil
	}
	var out []string
	for _, e := range all {
		if _, aside := asideName(e.Name()); !aside && strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.IsDir() || e.Type()&fs.ModeSymlink != 0 {
			out = append(out, e.Name())
		}
	}
	return out
}

// foundFolders are the folders named by an id, in the places of the layout v2
// says, of which the catalog has no title and no extra, by path: with what the
// catalog removed of their ids, and the folders that could not be read. only,
// unless "", is the one id looked for, and only where it can lie is looked.
func (r *removal) foundFolders(ctx context.Context, only string) (out []leftFolder, removed map[string]store.Removed, unread []string, err error) {
	// an episode's folder lies in its series', whichever that is: the series'
	// are listed for one, and for an id whose type no removal tells
	episodes := true
	if only != "" {
		told, err := store.RemovedIDs(ctx, r.conn, []string{only})
		if err != nil {
			return nil, nil, nil, err
		}
		if t, ok := told[only]; ok {
			episodes = t.Type == "episode"
		}
	}
	wanted := func(id string) bool { return only == "" || id == only }
	var all []leftFolder
	var series []leftFolder
	for _, p := range r.s.leftPlaces(r.v2) {
		if at := library.PathsOf(r.s.cfg).Holding(p.base).Root; r.apart[at] { // said, and not looked at
			if !slices.Contains(unread, at) {
				unread = append(unread, at)
			}
			continue
		}
		every := p.series && episodes // every series' folder, to look into
		dirs := []string{p.base}
		if p.shards {
			dirs = nil
			for _, shard := range entries(p.base, &unread) {
				if len(shard) == 2 && (only == "" || every || len(only) >= 2 && strings.EqualFold(shard, only[:2])) {
					dirs = append(dirs, filepath.Join(p.base, shard))
				}
			}
		}
		for _, dir := range dirs {
			for _, name := range entries(dir, &unread) {
				f := leftFolder{place: p, id: p.idOf(name), path: filepath.Join(dir, name)}
				if p.shards && (len(f.id) < 2 || !strings.EqualFold(f.id[:2], filepath.Base(dir))) {
					continue // not where a title's folder lies
				}
				if wanted(f.id) {
					all = append(all, f)
				}
				if every {
					series = append(series, f)
				}
			}
		}
	}
	ids := func(of []leftFolder) []string {
		out := make([]string, len(of))
		for i, f := range of {
			out[i] = f.id
		}
		return out
	}
	present, err := store.PresentIDs(ctx, r.conn, ids(series))
	if err != nil {
		return nil, nil, nil, err
	}
	for _, f := range series {
		if present[f.id] && filepath.Base(f.path) == f.id {
			episodes := filepath.Join(f.path, "episodes")
			p := leftPlace{base: episodes, root: f.place.root, stop: f.path, kind: leftPackage, record: true}
			for _, name := range entries(episodes, &unread) {
				if id := p.idOf(name); wanted(id) {
					all = append(all, leftFolder{place: p, id: id, path: filepath.Join(episodes, name)})
				}
			}
		}
	}
	if present, err = store.PresentIDs(ctx, r.conn, ids(all)); err != nil {
		return nil, nil, nil, err
	}
	if removed, err = store.RemovedIDs(ctx, r.conn, ids(all)); err != nil {
		return nil, nil, nil, err
	}
	for _, f := range all {
		// a name that is no id, and that no removal knows, is not a title's
		if _, gone := removed[f.id]; !present[f.id] && (gone || library.ValidID(f.id)) {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].path < out[j].path })
	slices.Sort(unread)
	return out, removed, unread, nil
}

// inFolder is what a walk of a leftover finds.
type inFolder struct {
	size int64
	// when anything in it, or the folder, was first and last written, and
	// which was first
	oldest, newest time.Time
	first          string
	// link, unreadable and original are the first such path, "" for none,
	// attached the first attached subtitle's and copied the first subtitle
	// file's a source's record holds a copy of.
	link, unreadable, original, attached, copied string
	// record is the item.json or metadata.json written last, and when.
	record   string
	recorded time.Time
}

// lookInto walks the folder f, following no link.
func lookInto(f leftFolder) inFolder {
	var out inFolder
	note := func(at *string, path string) {
		if *at == "" {
			*at = path
		}
	}
	// a link below the root, at the folder or above it
	root, dir := resolvedRoot(f.place.root), filepath.Dir(f.path)
	if real, err := storage.EvalSymlinks(dir); err != nil {
		note(&out.unreadable, dir)
	} else if rel, err := filepath.Rel(filepath.Clean(f.place.root), dir); err != nil || real != filepath.Join(root, rel) {
		note(&out.link, dir)
		return out
	}
	err := storage.WalkDir(f.path, func(path string, d fs.DirEntry, err error) error {
		var info fs.FileInfo
		if err == nil {
			info, err = d.Info()
		}
		if err != nil {
			if !notThere(err) {
				note(&out.unreadable, path)
			}
			return nil
		}
		at := info.ModTime()
		if at.After(out.newest) {
			out.newest = at
		}
		if out.oldest.IsZero() || at.Before(out.oldest) {
			out.oldest, out.first = at, path
		}
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			note(&out.link, path)
		case info.Mode().IsRegular():
			out.size += info.Size()
			rel, err := filepath.Rel(f.path, path)
			if err != nil || notAWorkers(f.place.layout(), filepath.ToSlash(rel)) {
				note(&out.original, path)
			}
			if isAttached(rel) {
				note(&out.attached, path)
			}
			if f.place.record && sourceSubtitle.MatchString(filepath.ToSlash(rel)) {
				note(&out.copied, path)
			}
			if name := d.Name(); (name == library.ItemFile || name == metadataFile) && at.After(out.recorded) {
				out.record, out.recorded = path, at
			}
		}
		return nil
	})
	if err != nil {
		note(&out.unreadable, f.path)
	}
	// the check the deletion makes of the versions' folders, which takes less
	// for a record than the names above: what it keeps is not offered
	if found, _, _ := originalsIn(f.path); len(found) > 0 {
		note(&out.original, found[0])
	}
	return out
}

// metadataFile is the record the catalog writes of a title beside item.json.
const metadataFile = "metadata.json"

// unknownEpisode is the folder of an episode in the series' folder f that the
// catalog neither has nor removed, "" for none.
func (r *removal) unknownEpisode(ctx context.Context, q library.Querier, f leftFolder) (string, error) {
	if !f.place.series {
		return "", nil
	}
	var unread []string // the walk of the folder says what cannot be read
	episodes := filepath.Join(f.path, "episodes")
	names := entries(episodes, &unread)
	ids := make([]string, len(names))
	for i, name := range names {
		ids[i] = f.place.idOf(name)
	}
	present, err := store.PresentIDs(ctx, q, ids)
	if err != nil {
		return "", err
	}
	removed, err := store.RemovedIDs(ctx, q, ids)
	if err != nil {
		return "", err
	}
	for i, id := range ids {
		if _, gone := removed[id]; !gone && !present[id] {
			return filepath.Join(episodes, names[i]), nil
		}
	}
	return "", nil
}

// writtenWithin is how long a folder of the kind kind is left alone after
// anything in it was written: what the worker that writes it may be silent for
// before the catalog takes its run for gone.
func (s *Service) writtenWithin(kind string) time.Duration {
	step := "package"
	if kind == leftHandoff {
		step = "transcode"
	}
	return s.cfg.RetryPolicy().Timeout(step)
}

// spotOf is where the folder f is deleted.
func spotOf(f leftFolder) spot {
	at := spot{path: f.path, real: f.path, stop: f.place.stop}
	if real, err := storage.EvalSymlinks(filepath.Dir(f.path)); err == nil {
		at.real = filepath.Join(real, filepath.Base(f.path))
	}
	return at
}

// judge says of each of the folders of one id, all of them, what it is: its
// state, and what there is to say of it. removed is what the catalog removed of
// the id, nil for nothing. It reads the catalog by q and changes nothing.
func (r *removal) judge(ctx context.Context, q library.Querier, folders []leftFolder, removed *store.Removed) ([]graph.Leftover, error) {
	found := make([]inFolder, len(folders))
	written := ""
	for i, f := range folders {
		found[i] = lookInto(f)
		if newest := found[i].newest; !newest.IsZero() && time.Since(newest) < r.s.writtenWithin(f.place.kind) && written == "" {
			written = fmt.Sprintf("%s was written at %s", f.path, newest.UTC().Format(time.RFC3339))
		}
	}
	out := make([]graph.Leftover, len(folders))
	for i, f := range folders {
		l := graph.Leftover{TitleID: f.id, Kind: f.place.kind, Path: f.path}
		if removed != nil {
			l.Title, l.RemovedAt = ptrStr(removed.Title), removed.At
		}
		in := found[i]
		if in.link == "" && in.unreadable == "" {
			l.SizeBytes = &in.size
		}
		unknown, usedBy := "", ""
		if in.link == "" && in.unreadable == "" && removed != nil {
			var err error
			if unknown, err = r.unknownEpisode(ctx, q, f); err != nil {
				return nil, err
			}
			if usedBy, err = r.usedBy(ctx, q, f); err != nil {
				return nil, err
			}
		}
		// after is whether at is after the removal, whatever the clocks differ
		after := func(at time.Time) bool {
			return removed != nil && removed.At != nil && at.After(removed.At.Add(clocksMayDiffer))
		}
		pack := f.place.kind == leftPackage
		switch {
		case in.link != "":
			l.State, l.Detail = leftLink, ptrStr("link: "+in.link)
		case in.unreadable != "":
			l.State, l.Detail = leftUnreadable, ptrStr("not read: "+in.unreadable)
		case removed == nil:
			l.State = leftUnknown
		case unknown != "":
			l.State, l.Detail = leftUnknown, ptrStr("no removal: "+unknown)
		case usedBy != "":
			l.State, l.Detail = leftInUse, ptrStr(usedBy)
		case in.original != "":
			l.State, l.Detail = leftOriginal, ptrStr("file: "+in.original)
		case pack && in.attached != "":
			l.State, l.Detail = leftRestorable, ptrStr("attached subtitle: "+in.attached)
		case pack && in.copied != "":
			l.State, l.Detail = leftRestorable, ptrStr("source subtitle: "+in.copied)
		case pack && after(in.recorded):
			l.State, l.Detail = leftRestorable, ptrStr("record: "+in.record)
		// written before the removal: a package's folder is one it kept, and so
		// is a handoff, unless it was asked to delete packages
		case !after(in.oldest) && (pack || !removed.Packages):
			l.State, l.Detail = leftKept, ptrStr(fmt.Sprintf("oldest: %s, written at %s", in.first, in.oldest.UTC().Format(time.RFC3339)))
		case written != "":
			l.State, l.Detail = leftWritten, ptrStr(written)
		default:
			l.State = leftRemovable
		}
		out[i] = l
	}
	return out, nil
}

// usedBy says which title of the catalog has a file in the folder f, "" when
// none has: asked as a removal asks of a package folder (keptIn, library.Look),
// by the folder's own path and by the one it had before it was left aside.
func (r *removal) usedBy(ctx context.Context, q library.Querier, f leftFolder) (string, error) {
	at := spotOf(f)
	var names []string // a series' folder holds its episodes'
	if inside, err := storage.ReadDir(filepath.Join(f.path, "episodes")); err == nil {
		for _, e := range inside {
			names = append(names, e.Name())
		}
	}
	places := []spot{at}
	if name, aside := asideName(filepath.Base(f.path)); aside {
		places = append(places, spot{path: filepath.Join(filepath.Dir(f.path), name), real: at.real})
	}
	for _, p := range places {
		by, err := r.keptIn(ctx, q, p, names)
		if err != nil {
			return "", err
		}
		if by != "" {
			return "item: " + by, nil
		}
	}
	file, hold := r.look.In(ctx, q, library.Going{Path: at.path, Real: at.real})
	switch {
	case hold.Unread != nil:
		return "", hold.Unread
	case hold.By != nil:
		return "item: " + hold.By.Item + ", file: " + file, nil
	}
	return "", nil
}

// Leftovers implements graph.LeftoverKeeper: a page of what lies on disk of
// titles and extras the catalog has no more, of the id titleID alone unless
// that is "". It changes nothing.
func (s *Service) Leftovers(ctx context.Context, titleID string, first, offset int32) (graph.LeftoverPage, error) {
	page := graph.LeftoverPage{Rows: []graph.Leftover{}, Unread: []string{}}
	r, release, err := s.removalOn(ctx, false, false, false)
	if err != nil {
		return page, err
	}
	defer release()
	r.lookAround(ctx)
	folders, removed, unread, err := r.foundFolders(ctx, titleID)
	if err != nil {
		return page, err
	}
	page.Unread = append(page.Unread, unread...)
	byID := map[string][]leftFolder{}
	for _, f := range folders {
		byID[f.id] = append(byID[f.id], f)
	}
	page.Total = int32(len(folders))
	if first < 1 || first > leftoversAtMost {
		first = leftoversDefault
	}
	from := min(max(int(offset), 0), len(folders))
	judged := map[string]graph.Leftover{} // by path
	for _, f := range folders[from:min(from+int(first), len(folders))] {
		if _, done := judged[f.path]; !done {
			rows, err := r.judge(ctx, r.conn, byID[f.id], removalOf(removed, f.id))
			if err != nil {
				return page, err
			}
			for _, l := range rows {
				judged[l.Path] = l
			}
		}
		page.Rows = append(page.Rows, judged[f.path])
	}
	return page, nil
}

func removalOf(removed map[string]store.Removed, id string) *store.Removed {
	if r, ok := removed[id]; ok {
		return &r
	}
	return nil
}

// anew judges the folder i of folders, the id's, as it is now at path, its
// place or beside it: the catalog asked again, and every folder of the id, one
// made in its place meanwhile among them. was is the folder first judged:
// another where it lay is one made again, and WRITTEN. there is false when
// nothing is at path.
func (r *removal) anew(ctx context.Context, q library.Querier, id string, folders []leftFolder, i int, path string,
	was fs.FileInfo) (l graph.Leftover, there bool, err error) {
	present, err := store.PresentIDs(ctx, q, []string{id})
	if err != nil {
		return l, false, err
	}
	removed, err := store.RemovedIDs(ctx, q, []string{id})
	if err != nil {
		return l, false, err
	}
	now := slices.Clone(folders)
	now[i].path = path
	if path != folders[i].path && exists(folders[i].path) {
		now = append(now, folders[i])
	}
	rows, err := r.judge(ctx, q, now, removalOf(removed, id))
	if err != nil {
		return l, false, err
	}
	l = rows[i]
	l.Path = folders[i].path
	at, err := storage.Lstat(path)
	if notThere(err) {
		return l, false, nil
	}
	switch {
	case present[id]:
		l.State, l.Detail = leftInUse, ptrStr("item: "+id)
	case l.State == leftRemovable && !os.SameFile(was, at):
		l.State, l.Detail = leftWritten, ptrStr("made again: "+folders[i].path)
	}
	return l, true, nil
}

// RemoveLeftovers implements graph.LeftoverKeeper: it deletes the REMOVABLE
// folders of the id titleID, a title or an extra the catalog removed, and
// answers those it kept. Each goes as a removal's package folder goes: asked
// once more whether something of the catalog reaches it, and never a file that
// may be an original with it. And each is judged anew as it goes (anew,
// clearJudged): what came since keeps it. An id the catalog has is refused.
func (s *Service) RemoveLeftovers(ctx context.Context, titleID string) (graph.LeftoverRemoval, error) {
	out := graph.LeftoverRemoval{Kept: []graph.Leftover{}}
	// packages, and never files: what may be an original stays with its folder
	r, release, err := s.removalOn(ctx, false, true, true)
	if err != nil {
		return out, err
	}
	defer release()
	r.caller = ctx
	if ok, err := r.lockRemoval(ctx, titleID, false); err != nil {
		return out, err
	} else if !ok {
		return out, graph.Refused(http.StatusConflict, codeItemBusy, "nothing was removed: %s is being removed already", titleID)
	}
	r.lookAround(ctx)
	tx, err := r.conn.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := library.LockItem(ctx, tx, titleID); err != nil {
		return out, err
	}
	present, err := store.PresentIDs(ctx, tx, []string{titleID})
	if err != nil {
		return out, err
	}
	if present[titleID] {
		return out, graph.Refused(http.StatusConflict, codeTitleStands, "nothing was removed: %s is in the catalog", titleID)
	}
	folders, removed, unread, err := r.foundFolders(ctx, titleID)
	if err != nil {
		return out, err
	}
	out.Unread = unread
	was := make([]fs.FileInfo, len(folders))
	for i, f := range folders {
		was[i], _ = storage.Lstat(f.path)
	}
	rows, err := r.judge(ctx, tx, folders, removalOf(removed, titleID))
	if err != nil {
		return out, err
	}
	leftoversJudged()
	f := &footprint{removedItem: removedItem{id: titleID}}
	for i, l := range rows {
		if l.State != leftRemovable {
			out.Kept = append(out.Kept, l)
			continue
		}
		var size int64
		var held *graph.Leftover // what says why it stays, judged anew
		asks := context.WithoutCancel(ctx)
		r.judged = func(now spot) (string, error) {
			l, there, err := r.anew(asks, tx, titleID, folders, i, now.path, was[i])
			if away := r.steady(asks); away != nil {
				return "", away
			}
			switch {
			case err != nil || !there:
				return "", err
			case l.State != leftRemovable:
				held = &l
				return l.State, nil
			}
			size = *l.SizeBytes
			return "", nil
		}
		went, notes := r.res.PackagesRemoved, len(r.notes)
		at, path := spotOf(folders[i]), folders[i].path
		// the storage it lies on, there since before it was looked for (lookAround)
		r.now, r.on = f.removedItem, map[string]string{f.id: library.PathsOf(s.cfg).Holding(path).StorageID()}
		err := r.removePackage(ctx, tx, f, at)
		if f.begun {
			ctx = context.WithoutCancel(ctx) // what began to go goes to its end
		}
		if r.res.PackagesRemoved > went {
			out.Removed++
			out.Bytes += size
			if exists(path) {
				l.State, l.Detail = leftWritten, ptrStr("made again: "+path)
				out.Kept = append(out.Kept, l)
			}
			continue
		}
		switch {
		case held != nil:
			l = *held
		case err != nil:
			l.Detail = ptrStr(err.Error())
		case len(r.notes) > notes:
			// what the deletion itself found: a file that may be an original,
			// or one a title has
			l.State, l.Detail = leftInUse, ptrStr(r.notes[len(r.notes)-1].text)
			if o := r.ownedIn(f, at); o.layout == handoffLayout && !o.strangersIn(at.real, nil).none() || strays(at.real, at.path) != "" {
				l.State = leftOriginal
			}
		default:
			continue // gone by itself
		}
		if err != nil {
			log.Printf("remove: the leftovers of %s: %s: %v", titleID, path, err)
		}
		// named where it lies: one that could not go back stays beside its place
		aside := asideOf(path)
		if info, e := storage.Lstat(aside); e == nil && os.SameFile(was[i], info) {
			l.Path = aside
		} else if l.Detail != nil && notThere(e) { // else another lies there, in the way
			l.Detail = ptrStr(strings.ReplaceAll(*l.Detail, aside, path))
		}
		out.Kept = append(out.Kept, l)
	}
	if len(rows) > 0 {
		log.Printf("remove: the leftovers of %s, by %s: removed=%d bytes=%d kept=%d", titleID, auth.Actor(ctx, "katalog-manager"),
			out.Removed, out.Bytes, len(out.Kept))
	}
	return out, nil
}
