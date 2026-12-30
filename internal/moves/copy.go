package moves

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

const (
	// The bytes between two syncs of a copy: firstPortion at the beginning, then
	// what the disk takes in about aim, up to mostPortion. Other accesses to a
	// storage that takes its time must not wait behind a portion, and a storage
	// that needs longer for one than storage.Answer counts as away. With 8 MiB
	// one that became slow from one moment to the next, down to 1 MB a second, is
	// there still.
	leastPortion = 64 << 10
	firstPortion = 1 << 20
	mostPortion  = 8 << 20
	aim          = time.Second
	// mostRead is the most one access reads or writes.
	mostRead = 1 << 20
	// partSuffix ends the name of a file that was not read back yet.
	partSuffix = ".moving"
	// readBacks is how often a file is copied that does not read back as it was
	// read before it is given up for now.
	readBacks = 3
)

// file is a file as it was when it was listed.
type file struct {
	size    int64
	changed time.Time
}

func fileOf(fi fs.FileInfo) file { return file{fi.Size(), fi.ModTime()} }

func (f file) is(g file) bool { return f.size == g.size && f.changed.Equal(g.changed) }

// near is is of a copy on another file system, which may keep whole seconds.
func (f file) near(g file) bool {
	d := f.changed.Sub(g.changed)
	return f.size == g.size && d < 2*time.Second && d > -2*time.Second
}

// tree is what lies in a folder: its files and its folders by their paths in it,
// "." itself, each folder with when it was changed last, read before what lies in
// it was listed. A folder that is not there has none.
type tree struct {
	files map[string]file
	dirs  map[string]time.Time
}

func (t tree) bytes() (n int64) {
	for _, f := range t.files {
		n += f.size
	}
	return n
}

// deepest are the folders of the tree, each after those that lie in it.
func (t tree) deepest() []string {
	out := make([]string, 0, len(t.dirs))
	for d := range t.dirs {
		out = append(out, d)
	}
	slices.Sort(out)
	slices.Reverse(out)
	return out
}

// notAFile is something in a title's folder that is no file and no folder.
type notAFile struct{ path string }

func (e *notAFile) Error() string { return e.path + " is no file and no folder" }

// errAgain says that the title's folder changed while it was looked at.
var errAgain = errors.New("the title's folder changed")

// list lists the folder root but what lies in but, "" for all of it, and calls
// each between two folders.
func list(root, but string, each func() error) (tree, error) {
	t := tree{map[string]file{}, map[string]time.Time{}}
	var in func(rel string) error
	in = func(rel string) error {
		if err := each(); err != nil {
			return err
		}
		at := filepath.Join(root, rel)
		fi, err := storage.Lstat(at)
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return &notAFile{at}
		}
		all, err := storage.ReadDir(at)
		if err != nil {
			return err
		}
		t.dirs[rel] = fi.ModTime()
		for _, e := range all {
			name := filepath.Join(rel, e.Name())
			switch {
			case name == but:
			case e.IsDir():
				if err := in(name); err != nil {
					return err
				}
			case !e.Type().IsRegular():
				return &notAFile{filepath.Join(root, name)}
			default:
				fi, err := e.Info()
				if err != nil {
					return err
				}
				t.files[name] = fileOf(fi)
			}
		}
		return nil
	}
	err := in(".")
	if err != nil && library.NotThere(err) {
		if len(t.dirs) == 0 {
			return t, nil
		}
		return t, errAgain
	}
	return t, err
}

// portion is how much is read or written at once.
type portion struct{ size int64 }

// took has the next portion be what a disk that took so long for n bytes does in
// about aim.
func (p *portion) took(n int64, d time.Duration) {
	switch {
	case d > aim:
		p.size /= 2
	case d < aim/2 && n >= p.size:
		p.size *= 2
	}
	p.size = min(max(p.size, leastPortion), mostPortion)
}

// meter holds what is read to the rate, and so what is written: a copy writes what it
// just read.
type meter struct{ free time.Time }

// takes notes n bytes at rate bytes a second, 0 for no limit.
func (m *meter) takes(n int64, rate int64) {
	if rate <= 0 {
		m.free = time.Time{}
		return
	}
	if now := time.Now(); m.free.Before(now) {
		m.free = now
	}
	m.free = m.free.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
}

// wait waits until the next bytes may go.
func (m *meter) wait(ctx context.Context) error { return sleep(ctx, time.Until(m.free)) }

func sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fixed reports whether the file rel of a title's folder is written once and never
// again: what lies in a version's folder, the original and its package, but the
// subtitles that were attached to it, and in an extra's.
func fixed(rel string) bool {
	if !strings.HasPrefix(rel, "versions/") && !strings.HasPrefix(rel, "extras/") {
		return false
	}
	_, attached := library.AttachedSum(filepath.Base(rel))
	return !attached
}

// part is the name the copy of a file has until it was read back.
func part(path string) string {
	return filepath.Join(filepath.Dir(path), "."+filepath.Base(path)+partSuffix)
}

func isPart(rel string) bool {
	name := path.Base(filepath.ToSlash(rel))
	return strings.HasPrefix(name, ".") && strings.HasSuffix(name, partSuffix)
}

// copyFile copies the file rel of the title's i-th folder, that is was, and reads
// it back.
func (r *run) copyFile(ctx context.Context, i int, rel string, was file) error {
	from, to := filepath.Join(r.src[i], rel), filepath.Join(r.at[i], rel)
	want, began := r.sums[from], time.Now()
	if sum, attached := library.AttachedSum(filepath.Base(rel)); attached && want == "" {
		want = sum
	}
	for try := 1; ; try++ {
		sum, err := r.write(ctx, from, part(to), was, try > 1)
		if err != nil {
			return err
		}
		if want != "" && sum != want {
			if try == 1 { // read once more, past what this machine has in memory
				continue
			}
			r.tellBroken(ctx, i, rel, began)
			return &stays{store.StaysDamaged, fmt.Sprintf("it has the hash %s, and its record says %s", sum, want), from}
		}
		r.s.at("written")
		back, err := r.readBack(ctx, part(to))
		if err != nil {
			return err
		}
		if back == sum {
			break
		}
		if try >= readBacks {
			return &fs.PathError{Op: "read back", Path: to, Err: fmt.Errorf("it is not as it was written, %d times", try)}
		}
	}
	if err := storage.Rename(part(to), to); err != nil {
		return err
	}
	r.done += was.size
	r.m.Copied, r.m.ReadBack = r.done, r.done
	return nil
}

// tellBroken says that the file rel of the title's i-th folder is not what its
// record says, where it is one of a version's package: a move reads every file of
// one, which is a full check of it. The version's original is none of them.
func (r *run) tellBroken(ctx context.Context, i int, rel string, since time.Time) {
	parts := strings.SplitN(filepath.ToSlash(rel), "/", 3)
	if len(parts) != 3 || parts[0] != "versions" || library.IsOriginalName(parts[2]) {
		return
	}
	library.KeepCheck(ctx, r.s.st.Pool(), r.s.files, parts[1], library.VersionDir(r.src[i], parts[1]), "", since, r.s.now(),
		&library.Broken{File: filepath.Join(r.src[i], rel), Reason: "its hash is not the one on record", Mismatch: true})
}

// write writes the file at from, that is was, to to, with its date, and has it on
// the disk; it answers its hash. past reads it from its disk, whatever this machine
// has of it in memory.
func (r *run) write(ctx context.Context, from, to string, was file, past bool) (string, error) {
	in, err := storage.Open(from)
	if library.NotThere(err) {
		return "", errAgain
	} else if err != nil {
		return "", err
	}
	defer in.Close()
	still := func() error {
		fi, err := in.Stat()
		if err == nil && !fileOf(fi).is(was) {
			return errAgain
		}
		return err
	}
	if err := still(); err != nil {
		return "", err
	}
	if past {
		if err := in.Forget(); err != nil {
			return "", err
		}
	}
	out, err := storage.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, library.FileMode)
	if err != nil {
		return "", r.noRoom(err)
	}
	shut := false
	defer func() {
		if !shut {
			_ = out.Close()
		}
	}()
	r.m.Copied, r.m.ReadBack, r.open = r.done, r.done, 0
	sum := sha256.New()
	var took time.Duration
	sync := func() error {
		began := time.Now()
		if err := out.Sync(); err != nil {
			return r.noRoom(err)
		}
		r.writing.took(r.open, took+time.Since(began))
		r.open, took = 0, 0
		return nil
	}
	err = r.each(ctx, in, &r.reading, &r.reads, sum, func(b []byte) error {
		for len(b) > 0 {
			n := min(int64(len(b)), r.writing.size)
			began := time.Now()
			if _, err := out.Write(b[:n]); err != nil {
				return r.noRoom(err)
			}
			took += time.Since(began)
			b = b[n:]
			r.open += n
			r.m.Copied += n
			if r.open >= r.writing.size {
				if err := sync(); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	if err := still(); err != nil {
		return "", err
	}
	if r.m.Copied-r.done != was.size {
		return "", errAgain
	}
	if err := sync(); err != nil {
		return "", err
	}
	shut = true
	if err := out.Close(); err != nil {
		return "", r.noRoom(err)
	}
	if err := storage.Chtimes(to, was.changed); err != nil {
		return "", err
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// readBack is the hash of the file at path as its disk has it.
func (r *run) readBack(ctx context.Context, path string) (string, error) {
	f, err := storage.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := f.Forget(); err != nil {
		return "", err
	}
	sum := sha256.New()
	err = r.each(ctx, f, &r.checking, &r.checks, sum, func(b []byte) error {
		r.m.ReadBack += int64(len(b))
		return nil
	})
	_ = f.Forget()
	return hex.EncodeToString(sum.Sum(nil)), err
}

// each reads f to its end, no quicker than the rate, into sum and do, and asks
// before each portion whether the move goes on.
func (r *run) each(ctx context.Context, f *storage.File, p *portion, m *meter, sum hash.Hash, do func([]byte) error) error {
	buf := make([]byte, mostRead)
	for {
		if err := r.goesOn(ctx); err != nil {
			return err
		}
		if err := m.wait(ctx); err != nil {
			return err
		}
		most := min(p.size, mostRead)
		if rate := r.rate(); rate > 0 {
			most = min(most, rate)
		}
		began := time.Now()
		n, err := f.Read(buf[:most])
		p.took(int64(n), time.Since(began))
		if n > 0 {
			m.takes(int64(n), r.rate())
			sum.Write(buf[:n])
			if err := do(buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		} else if err != nil {
			return err
		}
	}
}

// noRoom is err, and where it says that the storage the title goes to refused a write,
// for which it had said to have room, what the move waits for (Service.wrote).
func (r *run) noRoom(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		r.refused = true
		return &held{reason: store.MoveForRoom}
	}
	return err
}
