package library

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"time"

	"github.com/zaentrum/katalog-manager/internal/dblock"
	pacing "github.com/zaentrum/katalog-manager/internal/pace"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// How a title's files are read again (change L.C33 of the specification):
// gently. One file at a time, no quicker than library.move.rate, only within
// library.move.window, and never while a title moves, which goes first. The
// reading rests where it is, with the file shut, and goes on once it may: the
// file from where it was, unless it is another by its size or its date, and the
// files of the package read before it are not read twice. A version that was
// never verified is verified meanwhile, at full speed. A restart begins the
// reading anew.

// rereadLook is how often a reading looks whether it may go on.
const rereadLook = 10 * time.Second

// rereadMost is the most a reading reads at once; a test reads less.
var rereadMost = 1 << 20

// atReread is told after each part of a file a reading read, in tests alone.
var atReread func(path string, read int64)

var (
	// errStop ends a reading no one wants any more: the settings, or the lock.
	errStop = errors.New("the files are read again no more")
	// errMoved ends one of which the catalog holds something else now.
	errMoved = errors.New("the catalog holds another now")
)

// reading reads the files of one version, or one original, again.
type reading struct {
	v      *Verifier
	conn   *dblock.Conn
	rep    *VerifyReport
	wanted func(Settings) bool
	// same reports whether what is read is what the catalog holds still
	same func(context.Context) (bool, error)

	meter  pacing.Meter
	rate   int64 // bytes a second, 0 for no limit
	looked time.Time
	since  time.Time // when the file at hand was opened
	// stopped is why the reading ended though no file failed it
	stopped error
}

// hash is the hex sha256 of the file at path and its size, read as a title's
// files are read again (hashFile, at the pace of a second reading).
func (r *reading) hash(ctx context.Context, path string) (string, int64, error) {
	var f *storage.File
	shut := func() {
		if f != nil {
			_ = f.Close()
			f = nil
		}
	}
	defer shut()
	h := sha256.New()
	var off int64
	var was fs.FileInfo
	buf := make([]byte, rereadMost)
	for {
		if time.Since(r.looked) >= r.v.look {
			if err := r.may(ctx, shut); err != nil {
				r.stopped = err
				return "", 0, err
			}
		}
		if f == nil {
			opened, err := storage.Open(path)
			if err != nil {
				return "", 0, err
			}
			f = opened
			now, err := f.Stat()
			if err != nil {
				return "", 0, err
			}
			if was != nil && (now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime())) {
				h.Reset()
				off = 0
			}
			was, r.since = now, time.Now()
		}
		if err := r.meter.Wait(ctx); err != nil {
			return "", 0, err
		}
		most := int64(len(buf))
		if r.rate > 0 {
			most = min(most, r.rate)
		}
		n, err := f.ReadAt(buf[:most], off)
		h.Write(buf[:n])
		off += int64(n)
		r.meter.Takes(int64(n), r.rate)
		if atReread != nil && n > 0 {
			atReread(path, off)
		}
		if errors.Is(err, io.EOF) {
			return hex.EncodeToString(h.Sum(nil)), off, nil
		}
		if err != nil {
			return "", 0, err
		}
	}
}

// may returns once the reading may go on: it asks for the settings, the lock and
// what is read, and rests, its file shut (shut), while it is not the hours for
// it or a title moves. A version never verified is verified first.
func (r *reading) may(ctx context.Context, shut func()) error {
	q := r.conn.Q()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		r.looked = time.Now()
		if err := r.conn.Held(ctx); err != nil {
			return errStop
		}
		set, err := ReadSettings(ctx, q)
		if err != nil {
			return err
		}
		if !set.V2() || !r.wanted(set) {
			return errStop
		}
		r.rate = int64(set.MoveRate) << 20
		if set.VerifyNew {
			w, err := r.v.next(ctx, q)
			if err != nil {
				return err
			}
			if w != nil {
				shut()
				if err := r.v.verify(ctx, q, *w, r.rep); err != nil {
					return err
				}
				continue
			}
		}
		same, err := r.same(ctx)
		if err != nil {
			return err
		}
		if !same {
			return errMoved
		}
		free, err := r.v.free(ctx, q, set)
		if err != nil {
			return err
		}
		if free {
			return nil
		}
		shut()
		if err := pacing.Sleep(ctx, r.v.look); err != nil {
			return err
		}
	}
}

// free reports whether files may be read again now: within the hours of
// library.move.window, one that can't be read holding none, and no title moving.
func (v *Verifier) free(ctx context.Context, q Querier, set Settings) (bool, error) {
	hours, err := ParseWindow(set.MoveWindow)
	if err != nil || !hours.Contains(v.now()) {
		return false, nil
	}
	var moves bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_storagemoves') IS NOT NULL`).Scan(&moves); err != nil || !moves {
		return !moves && err == nil, err
	}
	var moving bool
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_storagemoves WHERE state IN ('copying', 'checking'))`).Scan(&moving)
	return !moving && err == nil, err
}
