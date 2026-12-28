package scanner

import (
	"context"
	"errors"
	"fmt"
	"hash/maphash"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// What a scan makes of a file it meets, and of one it does not meet: a file the
// catalog knows as it is writes nothing; a new one is taken in once it has not
// changed for scan.settle; and a title's file that a full walk did not meet is
// marked gone, when its own folder is there.

// maxYoung is how many files that are still being written a scan holds for its
// second look; those beyond are passed over at once.
const maxYoung = 10000

// marksAtOnce is how many files are marked in one statement, and askedAtOnce
// how many of the catalog's files are read in one.
const (
	marksAtOnce = 500
	askedAtOnce = 1000
)

// clockApart is how far ahead a file's time may be, on a disk whose clock is
// ahead, before it says nothing of when the file was written.
const clockApart = time.Minute

// settleOf reads scan.settle: a duration from 0 to 1 hour, 60 seconds without
// one or when it is none. The log says a value that is none once.
func (s *Scanner) settleOf(ctx context.Context, q store.Querier) time.Duration {
	set, err := store.SettingByKey(ctx, q, library.SettingScanSettle)
	if err != nil || set == nil || strings.TrimSpace(set.ValueText) == "" {
		return library.DefaultScanSettle
	}
	d, err := library.ParseDuration(set.ValueText)
	if err == nil && d <= library.MaxScanSettle {
		return d
	}
	if said, _ := s.saidSettle.Swap(set.ValueText).(string); said != set.ValueText {
		logf("scanner: %s is %q, which is no duration from 0 to 1 hour: %s is used", library.SettingScanSettle, set.ValueText,
			library.DefaultScanSettle)
	}
	return library.DefaultScanSettle
}

// youngFile is a new file that changed less than scan.settle ago, as the walk
// met it: its size and time then, and the root it was walked from.
type youngFile struct {
	root, path string
	size       int64
	modified   time.Time
}

// unsettled is how long the file of info has to stay as it is before it is
// taken in: 0 once it has not changed for scan.settle. ahead says that its time
// is in the future, and so tells nothing: it is taken in when it is the same
// after that long.
func (w *walkState) unsettled(info fs.FileInfo) (left time.Duration, ahead bool) {
	if w.settle == 0 {
		return 0, false
	}
	age := time.Since(info.ModTime())
	if age < -clockApart {
		return w.settle, true
	}
	return max(w.settle-age, 0), false
}

// settled reports whether the new file at path is to be taken in now. One that
// changed less than scan.settle ago is kept for the walk's second look, or
// passed over when there are too many of them.
func (s *Scanner) settled(ctx context.Context, xs *walkState, res *scanResult, root, path string, info fs.FileInfo) bool {
	if left, _ := xs.unsettled(info); left == 0 || xs.looked {
		return true
	}
	if len(xs.young) >= maxYoung {
		res.passes(ctx, path, model.ScanStillChanging, nil)
		return false
	}
	xs.young = append(xs.young, youngFile{root: root, path: path, size: info.Size(), modified: info.ModTime()})
	return false
}

// settledExtra is settled of an extra's file. One the catalog knows as an extra
// is always looked at.
func (s *Scanner) settledExtra(ctx context.Context, xs *walkState, res *scanResult, root, path string) bool {
	info, err := storage.Stat(path)
	if err != nil {
		return true // takeExtra says why
	}
	if left, _ := xs.unsettled(info); left == 0 || xs.looked {
		return true
	}
	if x, err := s.st.ExtraAt(ctx, path); err != nil || x != nil {
		return true
	}
	return s.settled(ctx, xs, res, root, path, info)
}

// secondLook looks once more at the new files that were still changing, after a
// wait long enough for those that settle within s.settleMost. One that settled
// is taken in; the others are passed over, and the next scan takes them.
func (s *Scanner) secondLook(ctx context.Context, xs *walkState, res *scanResult, lib *library.Paths, beat func()) error {
	if len(xs.young) == 0 {
		return ctx.Err()
	}
	var wait time.Duration
	needs := func(modified time.Time) time.Duration {
		if left := xs.settle - time.Since(modified); left <= xs.settle+clockApart {
			return left
		}
		return min(xs.settle, s.settleMost)
	}
	for _, y := range xs.young {
		if n := needs(y.modified); n <= s.settleMost {
			wait = max(wait, n)
		}
	}
	for until := time.Now().Add(wait); time.Now().Before(until); beat() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Until(until), time.Second)):
		}
	}
	young := xs.young
	xs.young, xs.looked = nil, true
	for _, y := range young {
		beat()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		info, err := storage.Stat(y.path)
		if err != nil {
			if !library.NotThere(err) {
				res.passes(ctx, y.path, model.ScanUnreadable, nil)
			}
			continue
		}
		left, ahead := xs.unsettled(info)
		same := info.Size() == y.size && info.ModTime().Equal(y.modified)
		if left > 0 && !(ahead && same && wait >= min(xs.settle, s.settleMost)) {
			logf("scanner: %s is still being written, and is left to the next scan", y.path)
			res.passes(ctx, y.path, model.ScanStillChanging, nil)
			continue
		}
		own, err := storage.Lstat(y.path)
		if err != nil {
			continue
		}
		s.processFile(ctx, y.root, y.path, fs.FileInfoToDirEntry(own), res, xs, lib)
		res.saw()
	}
	return ctx.Err()
}

// readable is what lies at path, its links followed, when it is a file the
// scanner may read. ok is false for one it passes over: it lists one that can't
// be read, and says nothing of one that went meanwhile or is a folder.
func (s *Scanner) readable(ctx context.Context, path string, res *scanResult, item *string) (info fs.FileInfo, ok bool) {
	// What it is comes first: a named pipe is opened once someone writes to it.
	info, err := storage.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		return nil, false
	}
	if err == nil {
		var f *storage.File
		if f, err = storage.Open(path); err == nil {
			defer f.Close()
			info, err = f.Stat()
		}
	}
	if err != nil {
		if _, link := storage.Lstat(path); library.NotThere(err) && (link != nil || item == nil) {
			return nil, false
		}
		logf("scanner: %s can't be read, and is passed over: %v", path, err)
		res.passes(ctx, path, model.ScanUnreadable, item)
		return nil, false
	}
	return info, info.Mode().IsRegular()
}

// knownFile is the asset at a path, as a scan compares its file with it.
type knownFile struct {
	id, item, kind string
	// typ is the type of the item.
	typ     string
	size    *int64
	primary bool
	// modified and missing are nil without migration 066, too.
	modified, missing *time.Time
}

// fileAt is the asset at path, nil when the catalog has none.
func (s *Scanner) fileAt(ctx context.Context, xs *walkState, path string) (*knownFile, error) {
	late := "NULL::timestamptz, NULL::timestamptz"
	if xs.marks {
		late = "filemodifiedat, missingsince"
	}
	var k knownFile
	err := s.st.Pool().QueryRow(ctx, `SELECT id, item_id, COALESCE(kind, 'primary'),
			COALESCE((SELECT i.type FROM com_nalet_katalog_items i WHERE i.id = a.item_id), ''),
			sizebytes, COALESCE(isprimary, false), `+late+`
		FROM com_nalet_katalog_playbackassets a WHERE path = $1 ORDER BY isprimary DESC NULLS LAST, id LIMIT 1`, path).
		Scan(&k.id, &k.item, &k.kind, &k.typ, &k.size, &k.primary, &k.modified, &k.missing)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &k, err
}

// meetKnown compares the file at path with what the catalog recorded of it: its
// size and when it was last modified. The same, and nothing is written.
// Different, and both are recorded, and the file is listed as changed; one that
// was gone is back. The title is not marked changed, and is not processed again.
// What a scan sees of a file's time first is recorded without a word.
func (s *Scanner) meetKnown(ctx context.Context, xs *walkState, res *scanResult, k *knownFile, path string, d fs.DirEntry, info fs.FileInfo) {
	size, modified := info.Size(), info.ModTime().Truncate(time.Microsecond)
	// What the catalog holds of a link may be the link's own size.
	same := k.size == nil || *k.size == 0 || *k.size == size || d.Type()&fs.ModeSymlink != 0 && *k.size == fileSize(d)
	unknown := k.size == nil || *k.size != size
	if !xs.marks {
		if k.primary && !unknown {
			return
		}
		if _, err := s.st.Pool().Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = $1, isprimary = true
			WHERE path = $2`, size, path); err != nil {
			res.fail(path, err)
		}
		return
	}
	kind := ""
	switch {
	case k.missing != nil:
		kind = model.ScanBack
	case !same || k.modified != nil && (unknown || !k.modified.Equal(modified)):
		kind = model.ScanChanged
	case k.primary && k.modified != nil:
		return
	case k.primary:
		if xs.first = append(xs.first, store.FileMark{AssetID: k.id, Path: path, Size: size, ModifiedAt: modified}); len(xs.first) >= marksAtOnce {
			s.writeFirst(ctx, xs)
		}
		return
	}
	if _, err := s.st.Pool().Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET sizebytes = $1, filemodifiedat = $2,
		missingsince = NULL, isprimary = true WHERE path = $3`, size, modified, path); err != nil {
		res.fail(path, err)
		return
	}
	if kind != "" {
		res.lists(ctx, path, model.ScanChanged, kind, &k.item, nil)
	}
}

// writeFirst keeps the marks of the files the scan saw first.
func (s *Scanner) writeFirst(ctx context.Context, xs *walkState) {
	if err := s.st.FirstMarks(ctx, xs.first); err != nil && ctx.Err() == nil {
		logf("scanner: when %d files were last modified could not be kept, the next scan does: %v", len(xs.first), err)
	}
	xs.first = xs.first[:0]
}

// walked is a folder the scan walked to its end, and what it was as the walk
// began.
type walked struct {
	dir, name string
	was       os.FileInfo
}

// there reports whether the folder is still the one that was walked, with a file
// in it.
func (w walked) there() bool {
	_, ok := library.StillThere(w.dir, w.was, nil)
	return ok && holdsFile(w.dir)
}

// innerFolder is an added folder of a library inside a folder the scan walks: a
// disk may be mounted at it, and be away while the folder around it is there. was
// is what it was as the walk began, nil for one that was away then, which is
// there once its disk came; and own says that it is of the library scanned.
type innerFolder struct {
	walked
	own bool
}

// holdsFile reports whether a file that is not hidden lies in dir or below it. A
// disk that is not mounted leaves its folder without one: empty, or with what a
// desktop left there.
func holdsFile(dir string) bool {
	real, err := storage.EvalSymlinks(dir)
	if err != nil {
		return false
	}
	found := false
	_ = storage.WalkDir(real, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && d != nil && d.IsDir():
			return fs.SkipDir
		case err != nil:
			return nil
		case path != real && strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		case d.IsDir():
			return nil
		}
		found = true
		return fs.SkipAll
	})
	return found
}

// lastThere is what there is of path: path itself, or the nearest folder above
// it that is there.
func lastThere(path string) string {
	for at := filepath.Clean(path); ; at = filepath.Dir(at) {
		if _, err := storage.Lstat(at); !library.NotThere(err) || at == filepath.Dir(at) {
			return at
		}
	}
}

// askInner asks the added folders inside the walked ones whether each is there,
// as it was when the walk began, with a file in it. In one that is not nothing
// is gone from then on, and one of the scan's library is listed as passed over,
// unless it is only empty and the catalog knows no file in it.
func (s *Scanner) askInner(ctx context.Context, xs *walkState, res *scanResult) {
	for _, f := range xs.inner {
		if xs.inUnread(f.dir) || f.there() {
			continue
		}
		say := f.own
		if _, err := storage.ReadDir(f.dir); say && err == nil && !holdsFile(f.dir) {
			known, err := s.knowsFilesIn(ctx, xs, f.dir)
			say = known || err != nil
		}
		xs.unread = append(xs.unread, f.dir)
		if say {
			logf("scanner: the folder %s of the library is away: nothing in it is marked gone", f.name)
			res.passesFolder(ctx, f.name)
		}
	}
}

// asker is holdsFile that asks of each folder once.
func asker() func(dir string) bool {
	held := map[string]bool{}
	return func(dir string) bool {
		h, asked := held[dir]
		if !asked {
			h = holdsFile(dir)
			held[dir] = h
		}
		return h
	}
}

// outOfReach is why the file at path in the walked folder dir, which is not
// there, may be out of reach and not gone, nil when it is gone: one rule for a
// title's file and an extra's. in is the folder it is out of reach in, "" when
// that is not known. unmounted are the paths of folders on volumes that are not
// mounted, and holds is asker's.
func outOfReach(dir, path string, unmounted []string, holds func(string) bool) (in string, why error) {
	last := lastThere(path)
	if _, err := library.EndOf(path, nil); err != nil {
		return last, err
	}
	if !holds(last) {
		return last, fmt.Errorf("the folder %s holds no file, its disk not mounted, it seems", last)
	}
	if mayBeUnmounted(dir, path, unmounted, holds) {
		return "", errors.New("it may be on a volume that is not mounted")
	}
	return "", nil
}

// mayBeUnmounted reports whether the file at path, which is not there, may lie
// on a volume that is not mounted, with a library's folder at one of the paths
// unmounted in it. Where such a volume was the catalog does not know: it may be
// at every folder on path below dir whose part of the library's folder holds no
// file.
func mayBeUnmounted(dir, path string, unmounted []string, holds func(string) bool) bool {
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	parts := strings.Split(rel, string(filepath.Separator))
	for _, u := range unmounted {
		in := strings.FieldsFunc(u, func(r rune) bool { return r == '/' })
		for at := 1; at+len(in) < len(parts); at++ {
			if slices.Equal(parts[at:at+len(in)], in) && !holds(filepath.Join(dir, filepath.Join(parts[:at+len(in)]...))) {
				return true
			}
		}
	}
	return false
}

// pathSeed is what the paths a scan met are told by.
var pathSeed = maphash.MakeSeed()

// meets keeps that the walk met a file at path. A path is kept as a number: a
// scan of 100,000 files holds a few megabytes of them.
func (w *walkState) meets(path string) { w.met[maphash.String(pathSeed, path)] = struct{}{} }

func (w *walkState) hasMet(path string) bool {
	_, ok := w.met[maphash.String(pathSeed, path)]
	return ok
}

// walkRoot walks the folder dir of a library, the default folder or an added
// one, which the catalog writes as name. A folder that is not there, can't be
// read, or holds no file while the catalog knows files in it is passed over:
// went is false then, and nothing in it is gone.
func (s *Scanner) walkRoot(ctx context.Context, dir, name string, xs *walkState, res *scanResult, visit fs.WalkDirFunc) (went bool, err error) {
	was, there := library.StillThere(dir, nil, nil)
	xs.innerOf(absOf(dir))
	files := xs.files
	if there {
		if err := storage.WalkDir(dir, visit); err != nil {
			return false, err
		}
	}
	if there && xs.files > files {
		xs.walked = append(xs.walked, walked{dir, name, was})
		s.askInner(ctx, xs, res)
		return true, nil
	}
	if _, err := storage.ReadDir(dir); err == nil {
		if known, err := s.knowsFilesIn(ctx, xs, dir); err != nil || !known {
			return there, nil
		}
	}
	res.passesFolder(ctx, name)
	xs.unread = append(xs.unread, absOf(dir))
	return false, nil
}

// innerOf keeps the libraries' folders inside dir, as they are now.
func (w *walkState) innerOf(dir string) {
	for _, f := range w.folders {
		if f.dir != dir && library.Within(dir, f.dir) {
			in, _ := library.StillThere(f.dir, nil, nil)
			w.inner = append(w.inner, innerFolder{walked{f.dir, f.name, in}, w.of != nil && f.library == w.of.ID})
		}
	}
}

// walkPaths looks at the reported paths in the folder dir of a library alone,
// which the catalog writes as name: at a file, at every file of a folder, and
// for a subtitle file at the videos it is named as. A path at which nothing lies
// is kept for markGone. A folder that is away is passed over, as by walkRoot:
// went is false then, and nothing in it is gone.
func (s *Scanner) walkPaths(ctx context.Context, dir, name string, xs *walkState, res *scanResult, visit fs.WalkDirFunc) (went bool, err error) {
	var paths []string
	for _, p := range xs.scan.paths {
		if in, _, ok := xs.folderOf(p); library.Within(dir, p) && (!ok || xs.of != nil && in.library == xs.of.ID) {
			paths = append(paths, p)
		}
	}
	if len(paths) == 0 {
		return false, nil
	}
	was, there := library.StillThere(dir, nil, nil)
	if !there || !holdsFile(dir) {
		if _, err := storage.ReadDir(dir); err == nil {
			if known, err := s.knowsFilesIn(ctx, xs, dir); err != nil || !known {
				return there, nil
			}
		}
		res.passesFolder(ctx, name)
		xs.unread = append(xs.unread, dir)
		return false, nil
	}
	xs.innerOf(dir)
	if xs.went == nil {
		xs.went = map[string]bool{}
	}
	one := func(path string) error {
		if xs.hasMet(path) {
			return nil
		}
		info, err := storage.Lstat(path)
		if err != nil {
			return nil // it went meanwhile, and that is reported too
		}
		return visit(path, fs.FileInfoToDirEntry(info), nil)
	}
	for _, p := range paths {
		info, err := storage.Lstat(p)
		switch {
		case isDetails(p) && (info == nil || !info.IsDir()):
			// Its titles' videos, also of a file that went: nothing of the
			// catalog lies at it.
			err = s.detailsReported(ctx, xs, p, one)
		case library.NotThere(err):
			xs.went[p] = true
			continue
		case err != nil:
			continue
		case info.IsDir():
			err = storage.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
				if err == nil && !d.IsDir() && xs.hasMet(path) {
					return nil
				}
				return visit(path, d, err)
			})
		case subExts[strings.ToLower(filepath.Ext(p))]:
			entries, _ := storage.ReadDir(filepath.Dir(p))
			for _, e := range entries {
				video := filepath.Join(filepath.Dir(p), e.Name())
				if videoExts[strings.ToLower(filepath.Ext(e.Name()))] && SidecarOf(video, p) {
					if err := one(video); err != nil {
						return false, err
					}
				}
			}
		default:
			err = one(p)
		}
		if err != nil {
			return false, err
		}
	}
	xs.walked = append(xs.walked, walked{dir, name, was})
	if len(xs.went) > 0 { // what went may have been one of them, its disk away
		s.askInner(ctx, xs, res)
	}
	return true, nil
}

// mayHaveGone reports whether the scan looks for the file at path when it did
// not meet it: a full walk does, one of reported paths when it, or a folder above
// it, is one at which nothing lies.
func (w *walkState) mayHaveGone(path string) bool {
	if w.scan.paths == nil {
		return true
	}
	for at := path; ; at = filepath.Dir(at) {
		if w.went[at] {
			return true
		}
		if at == filepath.Dir(at) {
			return false
		}
	}
}

// knowsFilesIn reports whether the catalog knows files of the scan's library in
// the folder dir, or of every one for a scan of every folder.
func (s *Scanner) knowsFilesIn(ctx context.Context, xs *walkState, dir string) (bool, error) {
	if xs.of == nil || !xs.marks {
		return s.st.KnowsFilesUnder(ctx, dir)
	}
	known := false
	err := s.eachFileOf(ctx, xs, dir, func(files []store.KnownFile) (bool, error) {
		known = known || len(files) > 0
		return !known, nil
	})
	return known, err
}

// eachFileOf hands do, a page at a time, the files of the library's titles that
// the catalog knows in dir and that this scan would meet there: none in a folder
// of another library inside it, and none in one that could not be read. do says
// whether to go on.
func (s *Scanner) eachFileOf(ctx context.Context, xs *walkState, dir string, do func([]store.KnownFile) (bool, error)) error {
	for after := ""; ; {
		files, last, err := s.st.FilesOfLibrary(ctx, xs.of.ID, dir, after, askedAtOnce)
		if err != nil {
			return err
		}
		own := files[:0]
		for _, f := range files {
			if in, _, ok := xs.folderOf(f.Path); (!ok || in.library == xs.of.ID) && !xs.inUnread(f.Path) {
				own = append(own, f)
			}
		}
		if on, err := do(own); err != nil || !on || last == "" {
			return err
		}
		after = last
	}
}

// inUnread reports whether path is or lies in a folder the walk could not read.
func (w *walkState) inUnread(path string) bool {
	for _, dir := range w.unread {
		if dir == path || library.Within(dir, path) {
			return true
		}
	}
	return false
}

// markGone marks the library's titles whose file a full walk did not meet, and
// lists them. Only a file that is not there and whose own folder is counts: one
// in a folder whose disk is away, before the walk or since, is left as it is,
// and its folder is listed as passed over. A disk that is mounted somewhere
// below a library's folder and is no folder of a library is told by what it
// leaves: a folder without a file. One that takes its folder with it can't be
// told from a folder someone deleted. Nothing is deleted.
func (s *Scanner) markGone(ctx context.Context, xs *walkState, res *scanResult, job string, beat func()) error {
	if xs.of == nil || !xs.marks {
		return nil
	}
	away := map[string]bool{}
	for _, w := range xs.walked {
		// The files that are not there; what one that may be out of reach lies in
		// is listed once.
		gone := func(files []store.KnownFile) (out []store.KnownFile, dirs []string) {
			holds := asker()
			for _, f := range files {
				beat()
				if _, err := storage.Lstat(f.Path); !library.NotThere(err) {
					continue
				}
				in, err := outOfReach(absOf(w.dir), f.Path, xs.unmounted, holds)
				if err == nil {
					out = append(out, f)
					continue
				}
				said := in
				if in == "" {
					said = filepath.Dir(f.Path)
				}
				if away[said] || len(away) >= maxYoung {
					continue
				}
				away[said] = true
				logf("scanner: whether %s is gone can't be told, and it is left as it is: %v", f.Path, err)
				if in != "" {
					dirs = append(dirs, in)
				}
			}
			return out, dirs
		}
		lost := false
		err := s.eachFileOf(ctx, xs, w.dir, func(files []store.KnownFile) (bool, error) {
			var unmet []store.KnownFile
			for _, f := range files {
				if !xs.hasMet(f.Path) && xs.mayHaveGone(f.Path) {
					unmet = append(unmet, f)
				}
			}
			// Asked twice, with the folder asked after each: a disk that went away
			// meanwhile, or was away for a moment, leaves no file taken for gone.
			for range 2 {
				if s.looking != nil {
					s.looking()
				}
				if len(unmet) == 0 {
					return ctx.Err() == nil, ctx.Err()
				}
				var dirs []string
				unmet, dirs = gone(unmet)
				if lost = !w.there(); lost {
					return false, nil
				}
				s.askInner(ctx, xs, res)
				unmet = slices.DeleteFunc(unmet, func(f store.KnownFile) bool { return xs.inUnread(f.Path) })
				for _, dir := range dirs {
					if !xs.inUnread(dir) {
						res.passes(ctx, dir, model.ScanFolderUnavailable, nil)
					}
				}
			}
			for len(unmet) > 0 {
				n := min(len(unmet), marksAtOnce)
				marked, err := s.st.MarkMissing(ctx, job, unmet[:n])
				if err != nil {
					return false, err
				}
				for _, f := range marked {
					logf("scanner: the file of item %s, %s, is gone: the title stays", f.ItemID, f.Path)
					res.lists(ctx, f.Path, model.ScanGone, model.ScanGone, &f.ItemID, nil)
				}
				unmet = unmet[n:]
			}
			return ctx.Err() == nil, ctx.Err()
		})
		if err != nil {
			return err
		}
		if lost {
			logf("scanner: the folder %s went away during the scan: nothing in it is marked gone", w.dir)
			res.passesFolder(ctx, w.name)
		}
	}
	return nil
}
