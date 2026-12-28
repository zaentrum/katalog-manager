package storage

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The folders of a storage, and what they and the files in them may be made
// with: the group writes too, as in the library.
var folders = []string{"movies", "series", ".work", ".work/incoming", ".work/extras", ".work/replace", ".work/inbox",
	".work/staging", ".work/trash"}

const (
	folderMode fs.FileMode = 0o775
	fileMode   fs.FileMode = 0o664
)

// NewID is a new id of a storage: a random UUID.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b) // it never fails (crypto/rand)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// Unfit says why a volume can't be a storage.
type Unfit struct {
	// Why is one of CantWrite, CantRename and NoCapitals.
	Why string
	Err error // what the file system said
}

// Why a volume can't be a storage.
const (
	CantWrite  = "write"
	CantRename = "rename"
	NoCapitals = "capitals"
)

func (e *Unfit) Error() string {
	return fmt.Sprintf("the volume can't be a storage (%s): %v", e.Why, e.Err)
}
func (e *Unfit) Unwrap() error { return e.Err }

// ErrNoAnswer is an access that did not come back in its time.
var ErrNoAnswer = errors.New("it does not answer")

// Within runs do, which accesses the volume root, on a thread of its own, and
// is ErrNoAnswer when it did not end within the limit: it then goes on by
// itself, and what it answers is dropped. Until it has ended every other is
// ErrNoAnswer at once: what one still does, as it takes a mark away, would undo
// what the next one did.
func Within(limit time.Duration, root string, do func() error) error {
	root = filepath.Clean(root)
	volumes.Lock()
	n := volumes.left[root]
	volumes.Unlock()
	if n > 0 {
		return ErrNoAnswer
	}
	done, left := make(chan error, 1), false // left is set with volumes held
	h := hooks.Load()
	go func() {
		defer func() {
			volumes.Lock()
			defer volumes.Unlock()
			if left {
				volumes.left[root]--
			}
		}()
		if h != nil && h.Before != nil {
			h.Before("try", root)
		}
		done <- do()
	}()
	over := time.NewTimer(limit)
	defer over.Stop()
	select {
	case err := <-done:
		return err
	case <-over.C:
	}
	volumes.Lock()
	defer volumes.Unlock()
	select {
	case err := <-done: // it ended in the very moment
		return err
	default:
	}
	left = true
	volumes.left[root]++
	return ErrNoAnswer
}

// volumes counts, for each, what was given up on Within and still runs.
var volumes = struct {
	sync.Mutex
	left map[string]int
}{left: map[string]int{}}

// ErrNotMounted says that the folder a volume is mounted at is not there.
var ErrNotMounted = errors.New("the volume's folder is not there")

// ErrSameVolume says that a volume is another one under a second name: a file
// written on the one is there on the other.
var ErrSameVolume = errors.New("a file written on the volume is on another storage too")

// Try finds whether the volume root can be a storage, and is an Unfit when it
// can't: it makes the storage's folders, writes a file in .work/, renames it
// into movies/, reads it back and removes it, and looks whether A and a are two
// names. others are the tops of the other storages, on none of which that file
// may be (ErrSameVolume). It is the caller's to run it Within a limit.
func Try(root string, others ...string) (err error) {
	// The volume's own folder is never made: where it is not, it is not mounted.
	if fi, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) || err == nil && !fi.IsDir() {
		return ErrNotMounted
	} else if err != nil {
		return &Unfit{CantWrite, err}
	}
	for _, dir := range folders {
		if err := os.MkdirAll(filepath.Join(root, dir), folderMode); err != nil {
			return &Unfit{CantWrite, err}
		}
	}
	name := make([]byte, 8)
	if _, err := rand.Read(name); err != nil {
		return err
	}
	// The name differs from its double in one letter's case alone.
	tail := ".storage-trial-" + hex.EncodeToString(name)
	from, to := filepath.Join(root, ".work", tail+"-A"), filepath.Join(root, "movies", tail+"-A")
	double := filepath.Join(root, "movies", tail+"-a")
	made := []string{from, to, double}
	defer func() {
		for _, path := range made {
			if gone := os.Remove(path); gone != nil && !errors.Is(gone, fs.ErrNotExist) && err == nil {
				err = &Unfit{CantWrite, gone}
			}
		}
	}()
	says := []byte(hex.EncodeToString(name) + "\n")
	if err := write(from, says); err != nil {
		return &Unfit{CantWrite, err}
	}
	if err := os.Rename(from, to); err != nil {
		return &Unfit{CantRename, err}
	}
	if got, err := os.ReadFile(to); err != nil || !bytes.Equal(got, says) {
		if err == nil {
			err = fmt.Errorf("the file reads %q, and %q was written", got, says)
		}
		return &Unfit{CantRename, err}
	}
	h := hooks.Load()
	switch _, err := os.Lstat(double); {
	case err == nil && h != nil && h.OneCase:
	case err == nil:
		return &Unfit{NoCapitals, errors.New("a file is there under its name in the other case")}
	case !errors.Is(err, fs.ErrNotExist):
		return &Unfit{CantWrite, err}
	}
	for _, other := range others {
		if _, err := os.Lstat(filepath.Join(other, "movies", filepath.Base(to))); err == nil {
			return ErrSameVolume
		}
	}
	return nil
}

// write writes a new file of b at path, and is nil once the disk has it.
func write(path string, b []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// WriteMark writes the mark m at the top of the volume root, once: where there
// is one, it stays, and is what is answered. The mark is written beside its
// place first and gets its name when it is whole.
func WriteMark(root string, m Mark) (Mark, error) {
	switch was, err := ReadMark(root); {
	case err == nil:
		return was, nil
	case !errors.Is(err, fs.ErrNotExist):
		return Mark{}, err
	}
	b, err := json.Marshal(m)
	if err != nil {
		return Mark{}, err
	}
	tmp := filepath.Join(root, MarkFile+"."+m.Storage+".part")
	if err := os.Remove(tmp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Mark{}, err
	}
	if err := write(tmp, append(b, '\n')); err != nil {
		return Mark{}, err
	}
	// A second name fails where the first is there, which a rename would
	// replace; a file system without second names has its look before alone.
	err = os.Link(tmp, filepath.Join(root, MarkFile))
	if err != nil && !errors.Is(err, fs.ErrExist) {
		if _, there := os.Lstat(filepath.Join(root, MarkFile)); errors.Is(there, fs.ErrNotExist) {
			err = os.Rename(tmp, filepath.Join(root, MarkFile))
		}
	}
	if gone := os.Remove(tmp); gone != nil && !errors.Is(gone, fs.ErrNotExist) && err == nil {
		err = gone
	}
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return Mark{}, err
	}
	return ReadMark(root)
}

// RemoveMark takes the mark m from the top of the volume root; another's stays.
func RemoveMark(root string, m Mark) error {
	switch is, err := ReadMark(root); {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case is != m:
		return fmt.Errorf("the mark at %s is another's", root)
	}
	return os.Remove(filepath.Join(root, MarkFile))
}
