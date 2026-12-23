// The files beside a title (change L.C9 of the specification): a household may
// keep a small details file beside a movie, a show or an episode, and a scan
// gives the title what it says (internal/details reads it). A scan writes
// nothing into a library's folder, and a file is read again only when its size
// or the time it was last modified changed.
package scanner

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

const (
	detailsExt  = ".nfo"
	movieNFO    = "movie.nfo"
	showNFO     = "tvshow.nfo"
	maxListings = 64
)

// Refresher asks enrichment for a title again, once a file beside it no longer
// gives what it gave: genresGone says that its genres were the file's.
type Refresher interface {
	EnrichAfterFile(ctx context.Context, id string, genresGone bool)
}

// WithEnrichment has the scanner ask e for a title whose details file went or
// no longer gives a field; without it enrichment gives the field its value at
// its next refresh.
func (s *Scanner) WithEnrichment(e Refresher) *Scanner {
	s.enrichment = e
	return s
}

// detailsState is what a walk keeps of the details files it reads.
type detailsState struct {
	// known are the records of the details files by item, of a full scan; a
	// scan of changes asks for each title's.
	known map[string][]store.SidecarFile
	// shows are the folders of shows looked at.
	shows map[string]bool
	// lost are the fields a title's files gave and give no more.
	lost map[string]map[string]bool
}

// detailsOf is the walk's state of the details files, nil when it reads none:
// without migration 071, with scan.sidecars off, or when either could not be
// read.
func (s *Scanner) detailsOf(ctx context.Context, sc *scan) *detailsState {
	q := s.st.Pool()
	ready, err := s.st.SidecarFilesReady(ctx, q)
	if err == nil && !ready {
		return nil
	}
	var on bool
	if err == nil {
		on, err = library.ScanSidecars(ctx, q)
	}
	d := &detailsState{shows: map[string]bool{}, lost: map[string]map[string]bool{}}
	if err == nil && on && sc.paths == nil {
		d.known, err = s.st.DetailsFileStates(ctx, "")
	}
	if err != nil {
		logf("scanner: what the catalog knows of the files beside titles could not be read, so this scan reads none: %v", err)
		return nil
	}
	if !on {
		return nil
	}
	return d
}

// recordsOf are the records of the item's details files.
func (s *Scanner) recordsOf(ctx context.Context, d *detailsState, item string) ([]store.SidecarFile, error) {
	if d.known != nil {
		return d.known[item], nil
	}
	m, err := s.st.DetailsFileStates(ctx, item)
	return m[item], err
}

// dirListing is the files of a folder, by their names.
type dirListing struct {
	ok    bool
	names []string
	lower map[string]string
}

// list is the files of dir, read once while the walk is near it: a video's
// subtitle files and its details file come of one reading.
func (w *walkState) list(dir string) *dirListing {
	// The second look at the new files sees the folders as they are now.
	if w.looked && !w.listedAgain {
		w.listings, w.listedAgain = nil, true
	}
	if l, ok := w.listings[dir]; ok {
		return l
	}
	l := &dirListing{}
	if entries, err := os.ReadDir(dir); err == nil {
		l.ok = true
		for _, e := range entries {
			if !e.IsDir() {
				l.names = append(l.names, e.Name())
			}
		}
	}
	if w.listings == nil || len(w.listings) >= maxListings {
		w.listings = map[string]*dirListing{}
	}
	w.listings[dir] = l
	return l
}

// find is the file of the folder named name, letter case aside: name itself
// before another spelling of it; "" without one.
func (l *dirListing) find(name string) string {
	if l.lower == nil {
		l.lower = make(map[string]string, len(l.names))
		for _, n := range l.names {
			k := strings.ToLower(n)
			if _, ok := l.lower[k]; !ok {
				l.lower[k] = n
			}
		}
	}
	if _, ok := slices.BinarySearch(l.names, name); ok {
		return name
	}
	return l.lower[strings.ToLower(name)]
}

// showFolder is the folder that names the show of the episode's file at
// absPath, as the scanner names the show (showName, showInFolder); "" when the
// file's name alone names it.
func (w *walkState) showFolder(absPath string) string {
	base, rel, added := "", "", false
	if f, r, ok := w.folderOf(absPath); ok {
		base, rel, added = f.dir, r, true
	} else {
		r, err := filepath.Rel(w.root, absPath)
		if err != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
			return ""
		}
		base, rel = w.root, filepath.ToSlash(r)
	}
	parts := strings.Split(rel, "/")
	for i := 0; i+2 < len(parts); i++ {
		if seriesFolderNames[strings.ToLower(parts[i])] && showTitle(parts[i+1]) != "" {
			return filepath.Join(base, filepath.FromSlash(strings.Join(parts[:i+2], "/")))
		}
	}
	if added && len(parts) > 1 && !seriesFolderNames[strings.ToLower(parts[0])] && showTitle(parts[0]) != "" {
		return filepath.Join(base, parts[0])
	}
	return ""
}

// isDetails reports whether path is named as a details file.
func isDetails(path string) bool { return strings.EqualFold(filepath.Ext(path), detailsExt) }

// detailsReported looks, for a scan of reported paths, at the videos of the
// titles the details file reported at path may be of, one of them that changed,
// came or went: one visits a video. Only videos the catalog has are looked at:
// a new one is reported itself.
func (s *Scanner) detailsReported(ctx context.Context, xs *walkState, path string, one func(string) error) error {
	if xs.details == nil {
		return nil
	}
	dir, name := filepath.Dir(path), filepath.Base(path)
	isVideo := func(n string) bool { return !strings.HasPrefix(n, ".") && videoExts[strings.ToLower(filepath.Ext(n))] }
	if strings.EqualFold(name, showNFO) {
		// A library's own folder names no show. Any episode under another
		// brings the show's folder to be looked at.
		if dir == xs.root || slices.ContainsFunc(xs.folders, func(f libraryFolder) bool { return f.dir == dir }) {
			return nil
		}
		return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case err != nil && d != nil && d.IsDir():
				return fs.SkipDir
			case err != nil || d.IsDir() || !isVideo(d.Name()):
				return nil
			}
			k, err := s.fileAt(ctx, xs, p)
			if err != nil || k == nil || !k.primary || k.typ != "episode" {
				return err
			}
			if err := one(p); err != nil {
				return err
			}
			return fs.SkipAll
		})
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil // the folder went: its videos are gone, not their details
	}
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || !isVideo(n) {
			continue
		}
		if !strings.EqualFold(name, movieNFO) && !strings.EqualFold(stripExt(n), stripExt(name)) {
			continue
		}
		video := filepath.Join(dir, n)
		switch k, err := s.fileAt(ctx, xs, video); {
		case err != nil:
			return err
		case k != nil:
			if err := one(video); err != nil {
				return err
			}
		}
	}
	return nil
}

// readDetails gives the title item, of the type typ, whose file is the video at
// video, what the details file beside it says: a movie's is the one named as
// the video, else movie.nfo where the folder holds no other title's video; an
// episode's is the one named as the video.
func (s *Scanner) readDetails(ctx context.Context, xs *walkState, res *scanResult, item, typ, video string) {
	if xs.details == nil || (typ != "movie" && typ != "episode") {
		return
	}
	dir := filepath.Dir(video)
	l := xs.list(dir)
	if !l.ok {
		return
	}
	had, err := s.recordsOf(ctx, xs.details, item)
	if err != nil {
		logf("scanner: the files beside item %s could not be read from the catalog: %v", item, err)
		res.tryAgain(video)
		return
	}
	name := l.find(stripExt(filepath.Base(video)) + detailsExt)
	if name == "" && typ == "movie" {
		if m := l.find(movieNFO); m != "" && s.aloneIn(ctx, xs, l, item, video) {
			name = m
		}
	}
	path := ""
	if name != "" {
		path = filepath.Join(dir, name)
	}
	var drop []string
	for _, r := range had {
		if r.Path != path {
			drop = append(drop, r.Path)
		}
	}
	s.takeDetails(ctx, xs, res, item, typ, video, path, had, drop)
}

// aloneIn reports whether the folder of l holds no video of another title than
// the item, whose file is video: an extra is no title's.
func (s *Scanner) aloneIn(ctx context.Context, xs *walkState, l *dirListing, item, video string) bool {
	dir := filepath.Dir(video)
	for _, n := range l.names {
		if n == filepath.Base(video) || strings.HasPrefix(n, ".") || !videoExts[strings.ToLower(filepath.Ext(n))] ||
			processing.IsDiscImage(n) {
			continue
		}
		other := filepath.Join(dir, n)
		if _, extra := xs.extraFileOf(other, n); extra {
			continue
		}
		if k, err := s.fileAt(ctx, xs, other); err == nil && k != nil && (k.item == item || k.kind == "trailer") {
			continue
		}
		return false
	}
	return true
}

// showDetails gives a show what the tvshow.nfo in the folder that names it
// says. episode is the file of one of its episodes, and series the series, ""
// to be asked for by the episode's item. Each folder is looked at once in a
// walk.
func (s *Scanner) showDetails(ctx context.Context, xs *walkState, res *scanResult, series, item, episode string) {
	if xs.details == nil {
		return
	}
	dir := xs.showFolder(episode)
	if dir == "" || xs.details.shows[dir] {
		return
	}
	if series == "" {
		err := s.st.Pool().QueryRow(ctx, `SELECT COALESCE(`+store.SeriesOfSQL("p", "g")+`, '')
			FROM com_nalet_katalog_items e
			LEFT JOIN com_nalet_katalog_items p ON p.id = e.parent_id
			LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
			WHERE e.id = $1`, item).Scan(&series)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && series == "" {
			return
		}
		if err != nil {
			logf("scanner: the series of item %s could not be read: %v", item, err)
			res.tryAgain(episode)
			return
		}
	}
	xs.details.shows[dir] = true
	l := xs.list(dir)
	if !l.ok {
		return
	}
	had, err := s.recordsOf(ctx, xs.details, series)
	if err != nil {
		logf("scanner: the files beside item %s could not be read from the catalog: %v", series, err)
		res.tryAgain(episode)
		return
	}
	path := ""
	if name := l.find(showNFO); name != "" {
		path = filepath.Join(dir, name)
	}
	// A show may lie in several folders: the file of another stays while it
	// is there.
	var drop []string
	for _, r := range had {
		switch {
		case r.Path == path:
		case filepath.Dir(r.Path) == dir:
			drop = append(drop, r.Path)
		default:
			if _, err := os.Lstat(r.Path); err != nil && library.NotThere(err) {
				drop = append(drop, r.Path)
			}
		}
	}
	s.takeDetails(ctx, xs, res, series, "series", episode, path, had, drop)
}

// takeDetails reads the details file at path, "" for none, of the item of the
// type typ unless it is the one the catalog knows, and writes what changed:
// the file's record, those of the paths drop forgotten, and what the item's
// files give. video is what a scan of changes tries again.
func (s *Scanner) takeDetails(ctx context.Context, xs *walkState, res *scanResult, item, typ, video, path string,
	had []store.SidecarFile, drop []string) {
	var put []store.SidecarFile
	if path != "" {
		f, wait := s.detailsFile(ctx, xs, res, item, typ, path, had)
		if wait {
			return // what there was stays until the file is written
		}
		if f != nil {
			put = append(put, *f)
		}
	}
	if len(put) == 0 && len(drop) == 0 {
		return
	}
	lost, err := s.st.PutDetails(ctx, item, put, drop)
	if err != nil {
		logf("scanner: what the files beside item %s say could not be kept, the next scan tries it again: %v", item, err)
		res.tryAgain(video)
		return
	}
	if len(lost) == 0 {
		return
	}
	if xs.details.lost[item] == nil {
		xs.details.lost[item] = map[string]bool{}
	}
	for _, field := range lost {
		xs.details.lost[item][field] = true
	}
}

// detailsFile is the record of the details file at path, nil when the catalog's
// says it already. wait says that the file cannot be read and changed less than
// scan.settle ago: it may still be being written, and nothing is said of it. A
// file that cannot be read is listed among the scan's files.
func (s *Scanner) detailsFile(ctx context.Context, xs *walkState, res *scanResult, item, typ, path string,
	had []store.SidecarFile) (record *store.SidecarFile, wait bool) {
	var prior *store.SidecarFile
	for i := range had {
		if had[i].Path == path {
			prior = &had[i]
		}
	}
	unreadable := func() { res.lists(ctx, path, model.ScanPassed, model.ScanDetailsUnreadable, &item, nil) }
	rec := store.SidecarFile{ItemID: item, Role: store.SidecarDetails, Path: path}
	// A link is followed, as a video's is.
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fs.ErrInvalid
	}
	if err == nil {
		modified := info.ModTime().Truncate(time.Microsecond)
		if prior != nil && prior.Modified != nil && prior.Size == info.Size() && prior.Modified.Equal(modified) {
			// Plain text under a details file's name, a release's note, is
			// listed by the scan that read it and by no other.
			if !prior.Readable && !prior.PlainText {
				unreadable()
			}
			return nil, false
		}
		var data []byte
		if data, err = readDetailsFile(path); err == nil {
			rec.Size, rec.Modified = info.Size(), &modified
			var f details.File
			if f, err = details.Parse(data); err == nil && f.Root != details.RootOf(typ) {
				err = errors.New("it starts with " + f.Root + ", and the title is a " + typ)
			}
			if err == nil {
				rec.Readable, rec.Gave = true, f.Gave
				return &rec, false
			}
			if left, ahead := xs.unsettled(info); left > 0 && !ahead {
				res.tryAgain(path)
				return nil, true
			}
			rec.PlainText = errors.Is(err, details.ErrPlainText)
		}
	}
	unreadable()
	// One that could not be opened is tried at every scan, and written once.
	if prior != nil && !prior.Readable && prior.Modified == nil && rec.Modified == nil {
		return nil, false
	}
	logf("scanner: the details file %s of item %s can't be read, and is passed over: %v", path, item, err)
	return &rec, false
}

// readDetailsFile is what the file at path holds, at most one byte more than a
// details file may be.
func readDetailsFile(path string) ([]byte, error) {
	// Not to wait for a writer, should the file have become a pipe meanwhile.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fs.ErrInvalid
	}
	return io.ReadAll(io.LimitReader(f, details.MaxSize+1))
}

// askEnrichment asks enrichment again for every title whose file no longer
// gives a field, one after another, beside the scan.
func (s *Scanner) askEnrichment(xs *walkState) {
	if xs.details == nil || len(xs.details.lost) == 0 || s.enrichment == nil {
		return
	}
	lost := xs.details.lost
	xs.details.lost = map[string]map[string]bool{}
	ids := make([]string, 0, len(lost))
	for id := range lost {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	s.running.Add(1)
	go func() {
		defer s.running.Done()
		for _, id := range ids {
			if s.life.Err() != nil {
				return
			}
			s.enrichment.EnrichAfterFile(s.life, id, lost[id][details.Genres])
		}
	}()
}
