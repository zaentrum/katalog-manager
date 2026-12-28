package scanner

import (
	"context"
	"errors"
	"os"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// With the setting library.layout=v2 a title's original is a source the
// library knows by its size and quick hash (migration 040). A file the walk
// meets at a path the catalog does not know is told by them first:
//   - an original still there (present) whose file is gone from its place has
//     moved: its title follows it, and nothing new is created;
//   - one still there whose file is in its place too is copied: the copy is no
//     title, and is left alone, said in the log;
//   - one deleted after packaging (or being deleted) arrived again: it is in
//     the library already, so it is no new title either, and is left alone,
//     said in the log: a better file is given to its title with
//     replaceSource;
//   - one another file took the place of as its title's (superseded), there
//     until the retire job retires it, is that title's old original — where
//     it lies, or a copy of it —, no new title, and is left alone, said in
//     the log; so is any original the library has at the file's very path
//     that is no title's file now (one kept beside the file that took its
//     place), whatever its quick hash, which an older row may not hold;
//   - one that waits to replace a title's file, and has its name here already,
//     is no title of its own (library.WaitsToReplace), and is asked nothing;
//   - any other is a new title, taken in as before, with its source.
// A file known at its path whose size changed before its record was written
// gets its quick hash again.

// fixity is what tells a file: its size and its quick hash.
type fixity struct {
	size int64
	qh1  string
}

// knownArrival tells the new file at path among the originals the library
// knows (see above). It answers the file's fixity, and whether the file is
// taken care of: moved, or left alone; nil with false when it cannot be read,
// and the walk passes over it for now.
func (s *Scanner) knownArrival(ctx context.Context, lib library.Paths, path string, res *scanResult) (*fixity, bool) {
	if waits, err := lib.WaitsToReplace(path); err != nil {
		logf("scanner: whether %s waits to replace a title's file could not be read, and it is passed over: %v", path, err)
		return nil, true
	} else if waits {
		logf("scanner: %s waits to replace a title's file, and is no title of its own", path)
		res.passes(ctx, path, model.ScanReplacing, nil)
		return nil, true
	}
	was, _ := storage.Stat(path)
	size, qh1, err := library.QH1(path)
	if err != nil {
		logf("scanner: %s cannot be read, and is passed over: %v", path, err)
		return nil, false
	}
	f := &fixity{size: size, qh1: qh1}
	pool := s.st.Pool()
	switch k, err := library.SourceAt(ctx, pool, path); {
	case err != nil:
		logf("scanner: the original at %s could not be read, and it is passed over: %v", path, err)
		return f, true
	case k != nil && (k.State == library.SourcePresent || k.State == library.SourceRetiring || k.State == library.SourceSuperseded):
		logf("scanner: %s is an original of item %s (%s) that is no title's file now: another file took its place, "+
			"and it is no title of its own", path, k.ItemID, k.State)
		res.passes(ctx, path, model.ScanSuperseded, &k.ItemID)
		return f, true
	}
	known, err := library.SourcesByFixity(ctx, pool, size, qh1)
	if err != nil {
		logf("scanner: the originals %s may be could not be read, and it is passed over: %v", path, err)
		return f, true
	}
	for _, k := range known {
		switch k.State {
		case library.SourcePresent:
			there, away := false, false
			if k.ArrivalPath != nil {
				there, away = fileThere(*k.ArrivalPath)
			}
			if away {
				s.wrongStorage(ctx, lib, k, path, res)
				return f, true
			}
			if there {
				logf("scanner: %s is a copy of the original of item %s at %s, and is no title of its own", path,
					k.ItemID, *k.ArrivalPath)
				res.passes(ctx, path, model.ScanCopy, &k.ItemID)
				return f, true
			}
			s.moved(ctx, lib, k, path, was, res)
			return f, true
		case library.SourceRetiring, library.SourceDeleted:
			when := "now"
			if k.DeletedAt != nil {
				when = "at " + library.Timestamp(*k.DeletedAt)
			} else if k.RetireEventAt != nil {
				when = "at " + library.Timestamp(*k.RetireEventAt)
			}
			logf("scanner: %s is already in the library as item %s (retired %s); use replaceSource to make it a new version",
				path, k.ItemID, when)
			res.passes(ctx, path, model.ScanAlreadyHeld, &k.ItemID)
			return f, true
		case library.SourceSuperseded:
			logf("scanner: %s is the old original of item %s, another file took its place, and is no title of its own: "+
				"the retire job retires it once the title's version made without it is complete and verified", path, k.ItemID)
			res.passes(ctx, path, model.ScanSuperseded, &k.ItemID)
			return f, true
		}
	}
	return f, false
}

// moved has the title of the source k follow its original to path: its
// primary asset and its source name the new place (library.Follow), and the
// subtitle files beside it are paired. One that is not there any more once they
// do, or that something else became of meanwhile, is left to the next scan.
func (s *Scanner) moved(ctx context.Context, lib library.Paths, k *library.Source, path string, was os.FileInfo, res *scanResult) {
	pool := s.st.Pool()
	old := ""
	if k.ArrivalPath != nil {
		old = *k.ArrivalPath
	}
	if err := lib.Follow(ctx, pool, k, path, was); errors.Is(err, library.ErrOtherStorage) {
		s.wrongStorage(ctx, lib, k, path, res)
		return
	} else if err != nil {
		logf("scanner: the original of item %s moved to %s, and the item could not follow, the next scan sees what is there: %v",
			k.ItemID, path, err)
		return
	}
	logf("scanner: the original of item %s moved from %s to %s", k.ItemID, old, path)
	res.itemsUpdated++
	why := "The file moved here from “" + old + "”."
	res.lists(ctx, path, model.ScanChanged, model.ScanMoved, &k.ItemID, &why)
	s.scanSidecars(ctx, pool, path, k.ItemID)
}

// wrongStorage lists the file at path, which holds the original k of a title that
// is kept on another storage. No title moves from one storage to another. Its own
// file is gone there, or its storage is away and can't say, so this may be the
// only one there is: it is listed with where it belongs, and is no copy that could
// go.
func (s *Scanner) wrongStorage(ctx context.Context, lib library.Paths, k *library.Source, path string, res *scanResult) {
	logf("scanner: %s holds the original of item %s, which is kept on another storage, and is no title of its own", path, k.ItemID)
	no, err := lib.Elsewhere(ctx, s.st.Pool(), k.ItemID, path, func(p library.Paths) string { return p.Arrivals })
	if err != nil || no == nil {
		logf("scanner: the storage of item %s could not be read, the next scan lists %s: %v", k.ItemID, path, err)
		return
	}
	res.lists(ctx, path, model.ScanPassed, model.ScanWrongStorage, &k.ItemID, &no.Message)
}

// addSource takes the new title's file in as its source, which its asset
// names.
func (s *Scanner) addSource(ctx context.Context, lib library.Paths, itemID, path string, f fixity) {
	pool := s.st.Pool()
	src, err := lib.AddSource(ctx, pool, itemID, path, f.size, f.qh1)
	if err != nil {
		logf("scanner: the source of item %s at %s could not be kept: %v", itemID, path, err)
		return
	}
	if _, err := pool.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET sourceid = $3 WHERE item_id = $1 AND path = $2`,
		itemID, path, src.ID); err != nil {
		logf("scanner: the asset of item %s could not name its source: %v", itemID, err)
	}
}

// refix gives the original at path of a title the scanner knows its source
// (one from before the v2 layout gets one) and, when the file's size changed
// before its record was written, its quick hash again.
func (s *Scanner) refix(ctx context.Context, lib library.Paths, itemID, path string, size int64) {
	pool := s.st.Pool()
	src, err := library.SourceAt(ctx, pool, path)
	if err == nil && src == nil {
		src, err = lib.EnsureSource(ctx, pool, itemID)
	}
	if err != nil || src == nil || src.SizeBytes == size || src.RecordedAt != nil {
		if err != nil {
			logf("scanner: the source of item %s at %s: %v", itemID, path, err)
		}
		return
	}
	sz, qh1, err := library.QH1(path)
	if err != nil {
		logf("scanner: %s cannot be read: %v", path, err)
		return
	}
	if err := library.Refix(ctx, pool, src.ID, sz, qh1); err != nil {
		logf("scanner: the source of item %s at %s: %v", itemID, path, err)
	}
}

// fileThere reports whether a file is at path, or may be, as its storage is away.
func fileThere(path string) (there, away bool) {
	fi, err := storage.Stat(path)
	return err == nil && fi.Mode().IsRegular(), library.StorageAway(err) != nil
}
