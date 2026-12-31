package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// The accesses to files that may lie on a storage. Each is that of the package
// os or path/filepath of its name, and exactly that while the catalog has one
// storage. With several, an access to one of them
//
//   - is not begun while the storage is away, or does not answer;
//   - runs on a thread of its own and is waited for Answer at most: a share
//     whose server is off never comes back. No more than mostBlocked threads
//     wait for a storage;
//   - says “not there”, or lists a folder, only when the storage's own mark was
//     read after it: an empty mount point, or another volume, has nothing of
//     its titles either, and says nothing of them;
//   - deletes, moves or makes something only when the mark was read right
//     before it, once it has its thread. RemoveAll reads it once for the files
//     of each folder.
//
// What is given up on is not undone: the share carries it out once it is back.
// So a storage with a change that is out, a deletion, a move, a link, a folder, a
// file made or written, is away until that has come back, also when it answers
// before: whatever is done there next finds what the change left, and none of it
// is undone behind its back. This process knows of its own changes alone; of
// another's, as a second instance's, it knows nothing.
//
// Every other answer is an Away. Whoever calls one of these takes it for “not
// known”, never for “gone”.

// guarded reports whether an access to path may have to ask a storage: a catalog
// of the process has several, or the path is on one this process does not know.
func guarded(path string) bool { return index.all.Load() != nil || Unknown(path) }

// access is what is asked of a storage: the kind of it and the path, whether it
// changes something there, and the storages whose marks are read right before it.
type access struct {
	op, path string
	changes  bool
	asks     []*Disk
}

// opRemove is the kind of an access that deletes.
const opRemove = "remove"

// run runs do, the access is, on a thread of its own while the storage d answers.
func run[T any](d *Disk, is access, do func() (T, error)) (T, error) {
	var none T
	if err := d.Connected(); err != nil {
		return none, err
	}
	over := time.NewTimer(d.most())
	defer over.Stop()
	select {
	case d.blocked <- struct{}{}:
	case <-over.C:
		return none, d.away(fmt.Sprintf("%d accesses to it wait for an answer", mostBlocked))
	}
	// Only now, as the wait for a thread may have been long.
	for _, of := range is.asks {
		if err := of.Ask(context.Background()); err != nil {
			<-d.blocked
			return none, err
		}
		over.Reset(d.most())
	}
	if err := d.Connected(); err != nil {
		<-d.blocked
		return none, err
	}
	type answer struct {
		of  T
		err error
	}
	done, left := make(chan answer, 1), false // left is set with d.mu held
	go func() {
		defer func() {
			d.mu.Lock()
			late := left
			d.mu.Unlock()
			if late {
				d.cameBack(is)
			}
			<-d.blocked
		}()
		d.hook(is.op, is.path)
		of, err := do()
		done <- answer{of, err}
	}()
	select {
	case a := <-done:
		return a.of, a.err
	case <-over.C:
	}
	d.mu.Lock()
	select {
	case a := <-done: // it came in the very moment
		d.mu.Unlock()
		return a.of, a.err
	default:
	}
	left = true
	d.left(is)
	d.mu.Unlock()
	go func() { _ = d.Ask(context.Background()) }() // it is there again once it answers this
	return none, d.away("it does not answer")
}

// look is run of an access that reads: “not there” is said by a storage whose
// mark was read after it alone.
func look[T any](path, op string, do func() (T, error)) (T, error) {
	d := diskOf(path)
	if d == nil {
		return do()
	}
	return lookAt(d, access{op: op, path: path}, do)
}

func lookAt[T any](d *Disk, is access, do func() (T, error)) (T, error) {
	of, err := run(d, is, do)
	if notThere(err) {
		if away := d.Ask(context.Background()); away != nil {
			var none T
			return none, away
		}
	}
	return of, err
}

// change is run of an access that deletes, moves or makes something: the mark
// is read right before it, and also after one that found nothing there.
func change(paths []string, op string, do func() error) error {
	var on []*Disk
	for _, path := range paths {
		if d := diskOf(path); d != nil {
			on = append(on, d)
		}
	}
	if len(on) == 0 {
		return do()
	}
	_, err := lookAt(on[0], access{op: op, path: paths[0], changes: true, asks: on}, func() (struct{}, error) { return struct{}{}, do() })
	return err
}

// There asks the storages the paths lie on for their marks now: nil when each is
// there, and where there is none to ask.
func There(ctx context.Context, paths ...string) error {
	for _, path := range paths {
		if d := diskOf(path); d != nil {
			if err := d.Ask(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// WasAway is why a storage the paths lie on is away, or was found so since: what
// failed on it meanwhile may have failed for that, and says nothing of its
// titles. It is nil where each was there all along.
func WasAway(ctx context.Context, since time.Time, paths ...string) *Away {
	for _, path := range paths {
		d := diskOf(path)
		if d == nil {
			continue
		}
		var away *Away
		if errors.As(d.Ask(ctx), &away) {
			return away
		}
		d.mu.Lock()
		was := d.last.After(since)
		d.mu.Unlock()
		if was {
			return d.away("it was away meanwhile")
		}
	}
	return nil
}

// Further reports whether path lies on a storage besides the first one. That is
// one volume, whose mark says of every folder on it that it is there: one that
// is empty is empty, and no disk's that is not mounted, as one of the first
// storage may be.
func Further(path string) bool {
	d := diskOf(path)
	return d != nil && !d.IsFirst()
}

func notThere(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// Stat is os.Stat. A link that leads to another storage asks that one.
func Stat(path string) (fs.FileInfo, error) {
	if !guarded(path) || !filepath.IsAbs(path) {
		return os.Stat(path)
	}
	fi, err := Lstat(path)
	if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
		return fi, err
	}
	to, err := EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	return Lstat(to)
}

// Lstat is os.Lstat.
func Lstat(path string) (fs.FileInfo, error) {
	return look(path, "lstat", func() (fs.FileInfo, error) { return os.Lstat(path) })
}

// Readlink is os.Readlink.
func Readlink(path string) (string, error) {
	return look(path, "readlink", func() (string, error) { return os.Readlink(path) })
}

// EvalSymlinks is filepath.EvalSymlinks, each step asked of the storage it is
// on: a link to a storage that is away keeps no thread of the one it lies on.
// The storage path itself lies on answers for the whole of it: the links above
// its top lie on none.
func EvalSymlinks(path string) (string, error) {
	if !guarded(path) || !filepath.IsAbs(path) {
		return filepath.EvalSymlinks(path)
	}
	d := diskOf(path)
	if d == nil {
		return evalSymlinks(path)
	}
	if err := d.Connected(); err != nil {
		return "", err
	}
	to, err := evalSymlinks(path)
	if notThere(err) {
		if away := d.Ask(context.Background()); away != nil {
			return "", away
		}
	}
	return to, err
}

func evalSymlinks(path string) (string, error) {
	const mostLinks = 255
	at, left, links := "/", strings.Split(filepath.Clean(path), "/"), 0
	for len(left) > 0 {
		name := left[0]
		switch left = left[1:]; name {
		case "", ".":
			continue
		case "..":
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		fi, err := Lstat(next)
		if err != nil {
			return "", err
		}
		if fi.Mode()&fs.ModeSymlink == 0 {
			if at = next; !fi.IsDir() && strings.Trim(strings.Join(left, ""), "/") != "" {
				return "", &fs.PathError{Op: "lstat", Path: path, Err: syscall.ENOTDIR}
			}
			continue
		}
		if links++; links > mostLinks {
			return "", errors.New("EvalSymlinks: too many links")
		}
		to, err := Readlink(next)
		if err != nil {
			return "", err
		}
		if filepath.IsAbs(to) {
			at = "/"
		}
		left = append(strings.Split(to, "/"), left...)
	}
	return at, nil
}

// ReadFile is os.ReadFile.
func ReadFile(path string) ([]byte, error) {
	return look(path, "read", func() ([]byte, error) { return os.ReadFile(path) })
}

// ReadDir is os.ReadDir. What it lists is what the storage holds: another
// volume in its place has other files, or none.
func ReadDir(path string) ([]fs.DirEntry, error) {
	d := diskOf(path)
	if d == nil {
		return os.ReadDir(path)
	}
	all, err := lookAt(d, access{op: "readdir", path: path}, func() ([]fs.DirEntry, error) { return os.ReadDir(path) })
	if err != nil {
		return nil, err
	}
	if err := d.Ask(context.Background()); err != nil {
		return nil, err
	}
	for i, e := range all {
		all[i] = entry{e, filepath.Join(path, e.Name())}
	}
	return all, nil
}

// entry is a folder's entry whose Info asks the storage as every access does.
type entry struct {
	fs.DirEntry
	path string
}

func (e entry) Info() (fs.FileInfo, error) { return Lstat(e.path) }

// WalkDir is filepath.WalkDir.
func WalkDir(root string, visit fs.WalkDirFunc) error {
	if !guarded(root) {
		return filepath.WalkDir(root, visit)
	}
	info, err := Lstat(root)
	if err != nil {
		err = visit(root, nil, err)
	} else {
		err = walk(root, entry{fs.FileInfoToDirEntry(info), root}, visit)
	}
	if errors.Is(err, fs.SkipDir) || errors.Is(err, fs.SkipAll) {
		return nil
	}
	return err
}

func walk(path string, d fs.DirEntry, visit fs.WalkDirFunc) error {
	if err := visit(path, d, nil); err != nil || !d.IsDir() {
		if err == fs.SkipDir && d.IsDir() {
			err = nil // the folder is skipped, and not what it lies in
		}
		return err
	}
	all, err := ReadDir(path)
	if err != nil {
		if err = visit(path, d, err); err != nil {
			if err == fs.SkipDir && d.IsDir() {
				err = nil
			}
			return err
		}
	}
	for _, e := range all {
		if err := walk(filepath.Join(path, e.Name()), e, visit); err != nil {
			if err == fs.SkipDir {
				break
			}
			return err
		}
	}
	return nil
}

// Glob is filepath.Glob of a pattern whose folder is no pattern itself.
func Glob(pattern string) ([]string, error) {
	dir := filepath.Dir(pattern)
	if diskOf(dir) == nil {
		return filepath.Glob(pattern)
	}
	all, err := ReadDir(dir)
	if notThere(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range all {
		if is, err := filepath.Match(filepath.Base(pattern), e.Name()); err != nil {
			return nil, err
		} else if is {
			out = append(out, filepath.Join(dir, e.Name()))
		}
	}
	return out, nil
}

// Remove is os.Remove.
func Remove(path string) error {
	return change([]string{path}, opRemove, func() error { return os.Remove(path) })
}

// RemoveAll is os.RemoveAll. On a storage it goes folder by folder, and file by
// file in it. The mark is read once for the files of a folder, right after they
// were listed and before the first of them goes: a package has thousands, and a
// share takes its time for each. The folder itself is asked for as every deletion
// is. The storage being away when nothing was found is an error, and not a folder
// that is gone.
func RemoveAll(path string) error {
	d := diskOf(path)
	if d == nil {
		return os.RemoveAll(path)
	}
	fi, err := Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !fi.IsDir():
		return Remove(path)
	}
	all, err := ReadDir(path) // the mark is read after it
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	// The files first, as long as the mark was read lately.
	slices.SortStableFunc(all, func(a, b fs.DirEntry) int {
		switch {
		case a.IsDir() == b.IsDir():
			return 0
		case b.IsDir():
			return -1
		}
		return 1
	})
	var first error
	for _, e := range all {
		at, err := filepath.Join(path, e.Name()), error(nil)
		if e.IsDir() || diskOf(at) != d {
			err = RemoveAll(at)
		} else if _, err = lookAt(d, access{op: opRemove, path: at, changes: true}, func() (struct{}, error) {
			return struct{}{}, os.Remove(at)
		}); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err != nil && first == nil {
			first = err
		}
		if away := new(Away); errors.As(err, &away) {
			return err
		}
	}
	if err := Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		if first != nil {
			return first
		}
		return err
	}
	return first
}

// Rename is os.Rename.
func Rename(from, to string) error {
	return change([]string{from, to}, "rename", func() error { return os.Rename(from, to) })
}

// Moves runs do, which moves from to to by another call than Rename.
func Moves(from, to string, do func() error) error { return change([]string{from, to}, "rename", do) }

// Link is os.Link.
func Link(old, new string) error {
	return change([]string{old, new}, "link", func() error { return os.Link(old, new) })
}

// Symlink is os.Symlink: where it leads is asked nothing.
func Symlink(to, path string) error {
	return change([]string{path}, "symlink", func() error { return os.Symlink(to, path) })
}

// Mkdir is os.Mkdir.
func Mkdir(path string, mode fs.FileMode) error {
	return change([]string{path}, "mkdir", func() error { return os.Mkdir(path, mode) })
}

// MkdirAll is os.MkdirAll.
func MkdirAll(path string, mode fs.FileMode) error {
	return change([]string{path}, "mkdir", func() error { return os.MkdirAll(path, mode) })
}

// Do runs do, which reads of path what no other of these does.
func Do(path, op string, do func() error) error {
	_, err := look(path, op, func() (struct{}, error) { return struct{}{}, do() })
	return err
}

// File is an os.File whose storage may go away while it is open.
type File struct {
	*os.File
	d *Disk
	// changes says that it was opened to be written: what is given up on of it
	// may still be written.
	changes bool
}

// Open is os.Open.
func Open(path string) (*File, error) { return OpenFile(path, os.O_RDONLY, 0) }

// OpenFile is os.OpenFile.
func OpenFile(path string, flag int, mode fs.FileMode) (*File, error) {
	d := diskOf(path)
	open := func() (*os.File, error) { return os.OpenFile(path, flag, mode) }
	if d == nil {
		f, err := open()
		if err != nil {
			return nil, err
		}
		return &File{File: f}, nil
	}
	is := access{op: "open", path: path}
	if flag&(os.O_WRONLY|os.O_RDWR|os.O_CREATE|os.O_TRUNC) != 0 {
		is.changes, is.asks = true, []*Disk{d}
	}
	left := make(chan struct{})
	f, err := lookAt(d, is, func() (*os.File, error) {
		f, err := open()
		select {
		case <-left: // nobody waits for it any more
			if err == nil {
				_ = f.Close()
			}
			return nil, fs.ErrClosed
		default:
		}
		return f, err
	})
	if err != nil {
		close(left)
		return nil, err
	}
	return &File{f, d, is.changes}, nil
}

// buffered runs do on a buffer of its own: an access given up on may still
// write into it.
func (f *File) buffered(op string, b []byte, do func([]byte) (int, error)) (int, error) {
	type got struct {
		n   int
		err error
	}
	own := make([]byte, len(b))
	if op == "write" {
		copy(own, b)
	}
	g, err := run(f.d, access{op: op, path: f.Name(), changes: op == "write"}, func() (got, error) {
		n, err := do(own)
		return got{n, err}, nil
	})
	if err != nil {
		return 0, err
	}
	if op == "read" {
		copy(b, own[:g.n])
	}
	return g.n, g.err
}

// Read is os.File's.
func (f *File) Read(b []byte) (int, error) {
	if f.d == nil {
		return f.File.Read(b)
	}
	return f.buffered("read", b, f.File.Read)
}

// ReadAt is os.File's.
func (f *File) ReadAt(b []byte, off int64) (int, error) {
	if f.d == nil {
		return f.File.ReadAt(b, off)
	}
	return f.buffered("read", b, func(b []byte) (int, error) { return f.File.ReadAt(b, off) })
}

// Write is os.File's.
func (f *File) Write(b []byte) (int, error) {
	if f.d == nil {
		return f.File.Write(b)
	}
	return f.buffered("write", b, func(b []byte) (int, error) {
		if f.d.refuse != nil {
			if err := f.d.refuse(f.Name(), len(b)); err != nil {
				return 0, &fs.PathError{Op: "write", Path: f.Name(), Err: err}
			}
		}
		return f.File.Write(b)
	})
}

// WriteString is os.File's.
func (f *File) WriteString(s string) (int, error) { return f.Write([]byte(s)) }

// WriteAt is os.File's.
func (f *File) WriteAt(b []byte, off int64) (int, error) {
	if f.d == nil {
		return f.File.WriteAt(b, off)
	}
	return f.buffered("write", b, func(b []byte) (int, error) { return f.File.WriteAt(b, off) })
}

// WriteTo is os.File's.
func (f *File) WriteTo(w io.Writer) (int64, error) {
	if f.d == nil {
		return f.File.WriteTo(w)
	}
	return io.Copy(w, struct{ io.Reader }{f})
}

// ReadFrom is os.File's.
func (f *File) ReadFrom(r io.Reader) (int64, error) {
	if f.d == nil {
		return f.File.ReadFrom(r)
	}
	return io.Copy(struct{ io.Writer }{f}, r)
}

func (f *File) do(op string, do func() error) error {
	if f.d == nil {
		return do()
	}
	_, err := run(f.d, access{op: op, path: f.Name(), changes: f.changes}, func() (struct{}, error) { return struct{}{}, do() })
	return err
}

// Sync is os.File's: what was written is on the disk when it is nil.
func (f *File) Sync() error { return f.do("sync", f.File.Sync) }

// Close is os.File's.
func (f *File) Close() error {
	if f.d == nil {
		return f.File.Close()
	}
	if err := f.d.Connected(); err != nil { // it is closed once the storage is back
		is := access{op: "close", path: f.Name(), changes: f.changes}
		if is.changes { // it may still write
			f.d.mu.Lock()
			f.d.left(is)
			f.d.mu.Unlock()
		}
		go func() {
			defer f.d.cameBack(is)
			f.d.hook(is.op, is.path)
			_ = f.File.Close()
		}()
		return err
	}
	return f.do("close", f.File.Close)
}

// Stat is os.File's.
func (f *File) Stat() (fs.FileInfo, error) {
	if f.d == nil {
		return f.File.Stat()
	}
	return run(f.d, access{op: "stat", path: f.Name()}, f.File.Stat)
}

// Readdirnames is os.File's. The end of the folder is said by a storage that is
// there alone.
func (f *File) Readdirnames(n int) ([]string, error) {
	if f.d == nil {
		return f.File.Readdirnames(n)
	}
	names, err := run(f.d, access{op: "readdir", path: f.Name()}, func() ([]string, error) { return f.File.Readdirnames(n) })
	if err == nil && len(names) > 0 {
		return names, nil
	}
	if away := f.d.Ask(context.Background()); away != nil {
		return nil, away
	}
	return names, err
}

// Plain is the file as the standard library knows it where it lies on no
// storage that may go away, so that what sends it may do so at its fastest.
func (f *File) Plain() io.ReadSeeker {
	if f.d == nil {
		return f.File
	}
	return f
}
