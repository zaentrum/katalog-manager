package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The records of a version folder and of an extra's folder, and the chain
// above them: .complete holds the hash of package.json, package.json the hash
// of checksums.sha256, and checksums.sha256 lists the record (version.json,
// extra.json) and every file of the package.
const (
	CompleteFile = ".complete"
	PackageFile  = "package.json"
	VersionFile  = "version.json"
	ExtraFile    = "extra.json"
)

// The folders of a version's package (a trailer of a version from before
// extras too), and of an extra's.
var (
	versionPackageDirs = []string{"hls", "subs", "trickplay", "trailers"}
	extraPackageDirs   = []string{"hls", "subs", "trickplay"}
)

// osArtefacts are the files operating systems and NAS software drop into
// shared folders, which no package holds (as the library's tools read one).
var osArtefacts = regexp.MustCompile(`^(\.DS_Store|\._.*|Thumbs\.db|desktop\.ini|@eaDir|\.@__thumb|#recycle|\.AppleDouble)$`)

// IsArtefact reports whether name is that of a file operating systems and
// NAS software drop into shared folders.
func IsArtefact(name string) bool { return osArtefacts.MatchString(name) }

// Broken says which file of a chain does not hold, and how. Cause is the error that
// says so, nil where the file was read and is not what the chain says: one that can't
// be read may be whole.
type Broken struct {
	File, Reason string
	Cause        error
	// Mismatch says that File's bytes are not the ones its chain names, and
	// Unlisted that File is one the chain does not list.
	Mismatch, Unlisted bool
}

func (e *Broken) Error() string { return e.File + ": " + e.Reason }

// The kinds of what a check found (Broken.How), as a version keeps them.
const (
	HowHash     = "hash"     // File doesn't match its hash
	HowMissing  = "missing"  // File is not there
	HowUnlisted = "unlisted" // File is not in the list of the version's files
	HowUnread   = "unread"   // File can't be read
)

// How is the kind of what was found; "" for another reason than these.
func (e *Broken) How() string {
	switch {
	case e.Cause != nil && NotThere(e.Cause):
		return HowMissing
	case e.Cause != nil:
		return HowUnread
	case e.Mismatch:
		return HowHash
	case e.Unlisted:
		return HowUnlisted
	}
	return ""
}

func broken(file, format string, args ...any) error {
	b := &Broken{File: file, Reason: fmt.Sprintf(format, args...)}
	for _, a := range args {
		if err, is := a.(error); is {
			b.Cause = err
		}
	}
	return b
}

// mismatch is broken of a file whose bytes are not the ones named.
func mismatch(file, format string, args ...any) error {
	return &Broken{File: file, Reason: fmt.Sprintf(format, args...), Mismatch: true}
}

// Chain is a version's or an extra's package as its chain records it.
type Chain struct {
	Package   Doc               // package.json
	Complete  string            // "sha256:<hex>" of package.json
	Listed    map[string]string // what checksums.sha256 lists: path → hex sha256
	SizeBytes int64             // the listed files' bytes, as found
	// Pending is a version a migration adopted before anything hashed its
	// package's files: package.json counts them and says its checksums are
	// pending, and there is no checksums.sha256 yet. Such a chain holds as
	// far as it goes, and proves no byte: Listed is nil.
	Pending bool
}

// ErrChecksumsPending is why a version whose chain is pending is not
// verified: the files of its package were never hashed.
var ErrChecksumsPending = errors.New("its package's checksums are pending: no file of it was hashed yet " +
	"(library-v2-fill-checksums.py closes the chain)")

// VerifyVersion checks the chain of the version folder dir: .complete is the
// hash of package.json, package.json's checksums the hash of
// checksums.sha256, which lists exactly version.json and the files under
// hls/, subs/ and trickplay/, as many as it says and of the bytes it says,
// and version.json's digest. full hashes every listed file too, verifyReads
// of them at once: of several that do not hold, the error names the first
// by name, as hashing them one after another does.
//
// A subtitle attached to the version (attached.go), after its package
// completed or before, while the version was taken in, is no file of the
// package, and its chain does not cover it:
// its file in subs/, unless checksums.sha256 lists it, counts neither as a
// file of the package nor as one unlisted, and full checks its bytes against
// the hash its name gives them.
//
// A version adopted with its checksums pending has no checksums.sha256 to
// hold its files against: its chain is checked as far as it goes (.complete,
// package.json, and the files and the bytes package.json counted) and
// answered with Pending set, whatever full asks. A caller that needs the
// bytes proven refuses such a chain (ErrChecksumsPending).
func VerifyVersion(dir string, full bool) (*Chain, error) {
	return VerifyVersionContext(context.Background(), dir, full)
}

// VerifyVersionContext is VerifyVersion, given up once ctx ends: its error
// then names the file it was at, the first by name of those it was reading.
func VerifyVersionContext(ctx context.Context, dir string, full bool) (*Chain, error) {
	return verifyChain(ctx, dir, VersionFile, versionPackageDirs, full, verifyReads)
}

// VerifyExtra checks the chain of an extra's folder as VerifyVersion checks a
// version's, its record extra.json.
func VerifyExtra(dir string, full bool) (*Chain, error) {
	return verifyChain(context.Background(), dir, ExtraFile, extraPackageDirs, full, verifyReads)
}

// verifyChain checks the chain of the folder dir, its record record and its
// package's files under dirs, reading reads of its files at once
// (verifyReads; a test reads one at a time to compare).
func verifyChain(ctx context.Context, dir, record string, dirs []string, full bool, reads int) (*Chain, error) {
	return verifyChainBy(ctx, dir, record, dirs, full, reads, hashFile)
}

// verifyChainBy is verifyChain, hashing a file with hash: the second reading of
// a title's files reads them to its own pace (reread.go).
func verifyChainBy(ctx context.Context, dir, record string, dirs []string, full bool, reads int,
	hash func(context.Context, string) (string, int64, error)) (*Chain, error) {
	c := &Chain{}
	at := func(name string) string { return filepath.Join(dir, name) }
	complete, err := storage.ReadFile(at(CompleteFile))
	if err != nil {
		return nil, broken(at(CompleteFile), "%v", err)
	}
	c.Complete = strings.TrimSpace(string(complete))
	pkg, err := storage.ReadFile(at(PackageFile))
	if err != nil {
		return nil, broken(at(PackageFile), "%v", err)
	}
	if c.Complete != "sha256:"+SHA256(pkg) {
		return nil, mismatch(at(CompleteFile), "it says %s, and package.json's hash is sha256:%s", c.Complete, SHA256(pkg))
	}
	if c.Package, err = DecodeDoc(pkg); err != nil {
		return nil, broken(at(PackageFile), "no JSON object: %v", err)
	}
	cs, _ := c.Package.Get("checksums")
	sums, _ := cs.(Doc)
	file := str(sums, "file")
	if file != SumsFile {
		return nil, broken(at(PackageFile), "its checksums name the file %q, not %s", file, SumsFile)
	}
	if p, _ := sums.Get("pending"); p == true {
		c.Pending = true
		switch {
		case record != VersionFile:
			return nil, broken(at(PackageFile), "its checksums are pending, which only a version's are")
		case statOK(at(SumsFile)):
			return nil, broken(at(SumsFile), "it is there while package.json says its checksums are pending")
		}
	} else {
		listing, err := storage.ReadFile(at(SumsFile))
		if err != nil {
			return nil, broken(at(SumsFile), "%v", err)
		}
		if want := str(sums, "sha256"); want != "sha256:"+SHA256(listing) {
			return nil, mismatch(at(SumsFile), "package.json says its hash is %s, and it is sha256:%s", want, SHA256(listing))
		}
		if c.Listed, err = ReadChecksums(at(SumsFile)); err != nil {
			return nil, broken(at(SumsFile), "%v", err)
		}
	}
	present := map[string]bool{}
	if _, err := storage.Stat(at(record)); err == nil {
		present[record] = true
	}
	var attached []string // the files of the version's attached subtitles the chain does not list
	for _, d := range dirs {
		root := at(d)
		err := storage.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) && path == root {
					return nil
				}
				return err
			}
			if osArtefacts.MatchString(e.Name()) {
				if e.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !e.IsDir() {
				rel, err := filepath.Rel(dir, path)
				if err != nil {
					return err
				}
				rel = filepath.ToSlash(rel)
				if _, listed := c.Listed[rel]; record == VersionFile && !listed && isAttachedFile(rel) {
					attached = append(attached, rel)
					return nil
				}
				present[rel] = true
			}
			return nil
		})
		if err != nil {
			return nil, broken(root, "%v", err)
		}
	}
	if full {
		// an attached subtitle's bytes are no package's: they count for none
		subtitle := func(ctx context.Context, i int) (int64, error) {
			rel := attached[i]
			sum, _ := AttachedSum(filepath.Base(rel))
			digest, _, err := hash(ctx, at(rel))
			if err != nil {
				return 0, broken(at(rel), "%v", err)
			}
			if digest != sum {
				return 0, mismatch(at(rel), "an attached subtitle whose hash is sha256:%s, and its name says %s", digest, sum)
			}
			return 0, nil
		}
		if _, err := checkFiles(ctx, reads, len(attached), subtitle); err != nil {
			return nil, err
		}
	}
	if c.Pending {
		// what can be held against the record is what it counted
		for name := range present {
			fi, err := storage.Stat(at(name))
			if err != nil {
				return nil, broken(at(name), "%v", err)
			}
			c.SizeBytes += fi.Size()
		}
		if n, ok := number(sums, "files"); !ok || n != float64(len(present)) {
			return nil, broken(at(PackageFile), "the folder holds %d files, and package.json counted %v", len(present), n)
		}
		if n, ok := number(sums, "bytes"); !ok || n != float64(c.SizeBytes) {
			return nil, broken(at(PackageFile), "the folder's files hold %d bytes, and package.json counted %v", c.SizeBytes, n)
		}
		return c, nil
	}
	var missing, unlisted []string
	for name := range c.Listed {
		if !present[name] {
			missing = append(missing, name)
		}
	}
	for name := range present {
		if _, ok := c.Listed[name]; !ok {
			unlisted = append(unlisted, name)
		}
	}
	sort.Strings(missing)
	sort.Strings(unlisted)
	if len(missing) > 0 {
		return nil, &Broken{File: at(missing[0]), Cause: fs.ErrNotExist,
			Reason: fmt.Sprintf("checksums.sha256 lists it, and it is not there (%d listed files missing)", len(missing))}
	}
	if len(unlisted) > 0 {
		return nil, &Broken{File: at(unlisted[0]), Unlisted: true,
			Reason: fmt.Sprintf("it is not listed in checksums.sha256 (%d files unlisted)", len(unlisted))}
	}
	if n, ok := number(sums, "files"); ok && n != float64(len(c.Listed)) {
		return nil, broken(at(SumsFile), "it lists %d files, and package.json says %v", len(c.Listed), n)
	}
	names := make([]string, 0, len(c.Listed))
	for name := range c.Listed {
		names = append(names, name)
	}
	sort.Strings(names)
	listed := func(ctx context.Context, i int) (int64, error) {
		name, path := names[i], at(names[i])
		if name == record || full {
			digest, size, err := hash(ctx, path)
			if err != nil {
				return 0, broken(path, "%v", err)
			}
			if digest != c.Listed[name] {
				return 0, mismatch(path, "its hash is sha256:%s, and checksums.sha256 lists %s", digest, c.Listed[name])
			}
			return size, nil
		}
		fi, err := storage.Stat(path)
		if err != nil {
			return 0, broken(path, "%v", err)
		}
		return fi.Size(), nil
	}
	if c.SizeBytes, err = checkFiles(ctx, reads, len(names), listed); err != nil {
		return nil, err
	}
	if n, ok := number(sums, "bytes"); ok && n != float64(c.SizeBytes) {
		return nil, broken(at(SumsFile), "the files it lists hold %d bytes, and package.json says %v", c.SizeBytes, n)
	} else if !ok {
		return nil, broken(at(PackageFile), "its checksums say no bytes")
	}
	return c, nil
}

// verifyReads is how many files of a package a verification reads at once.
// A package's files are many and most of them small (an episode's are some
// thousands, of a few hundred kilobytes each), and on a network share over
// slow disks a file's open and first read, a round trip and a seek, cost
// more than its bytes: read one after another, a verification waits on the
// share most of the time. Four reads at once wait together, some four times
// as fast while the waits are the cost; more would add seeks among the
// packager's writes and the players' reads, which the same disks serve, for
// less and less. A verification holds four of SHA256FileContext's buffers (a
// megabyte each) at most.
const verifyReads = 4

// hashFile hashes a file of a package as a verification reads it:
// SHA256FileContext (a test's stand in for a share slow to answer, or one
// that fails a read).
var hashFile = SHA256FileContext

// errUnchecked is the answer of a file checkFiles did not check, which it
// never gives: it checks every file before the first that fails.
var errUnchecked = errors.New("the file was not checked")

// checkFiles checks the files 0 to n-1 with check, reads of them at once, and
// answers the bytes check counted of them, summed, or the error of the first
// of them, in that order, whose check failed: what checking them one after
// another answers, whichever finishes first. The files are handed out in
// their order, so that every file before one that fails was handed out: once
// one fails, no file is handed out any more, those after it being read are
// given up (the context their check is given ends), and those before it are
// read to their end, as one of them failing is the error to answer. ctx
// ending ends the context of every check; every check has returned when
// checkFiles does.
func checkFiles(ctx context.Context, reads, n int, check func(ctx context.Context, i int) (int64, error)) (int64, error) {
	if n == 0 {
		return 0, nil
	}
	sizes, errs := make([]int64, n), make([]error, n)
	for i := range errs {
		errs[i] = errUnchecked // until its check answers: a file not checked holds nothing
	}
	// a reader reads the file at (-1: none) with ctx, which stop ends
	type reader struct {
		at   int
		ctx  context.Context
		stop context.CancelFunc
	}
	readers := make([]reader, max(1, min(reads, n)))
	for r := range readers {
		readers[r].at = -1
		readers[r].ctx, readers[r].stop = context.WithCancel(ctx)
	}
	var mu sync.Mutex
	next, first := 0, n // the file handed out next; the first whose check failed, n for none
	take := func(r int) (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		readers[r].at = -1
		if next >= first { // every file handed out, or one failed
			return 0, false
		}
		readers[r].at, next = next, next+1
		return readers[r].at, true
	}
	answer := func(i int, size int64, err error) {
		mu.Lock()
		defer mu.Unlock()
		sizes[i], errs[i] = size, err
		if err != nil && i < first {
			first = i
			for _, x := range readers {
				if x.at > i {
					x.stop() // its file comes after one that failed: no one needs its answer
				}
			}
		}
	}
	var wg sync.WaitGroup
	for r := range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer readers[r].stop()
			for {
				i, ok := take(r)
				if !ok {
					return
				}
				size, err := check(readers[r].ctx, i)
				answer(i, size, err)
			}
		}()
	}
	wg.Wait()
	var total int64
	for i := range n {
		if errs[i] != nil {
			return 0, errs[i]
		}
		total += sizes[i]
	}
	return total, nil
}

// str is d's key as a string, "" when it is none.
func str(d Doc, key string) string {
	v, _ := d.Get(key)
	s, _ := v.(string)
	return s
}

// number is d's key as a number.
func number(d Doc, key string) (float64, bool) {
	v, _ := d.Get(key)
	return toFloat(v)
}
