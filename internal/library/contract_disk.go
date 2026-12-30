package library

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// What the contract asks right before an original is deleted
// (deletion_problems of its record logic): of the file itself, read whole, and
// of the package that stands for it, on the disk. The deletion check reads no
// file, and what it went by may be hours old. A function here is the record
// logic's of the same name, and anything it can't tell is a problem.

// noBytes is the sha256 of nothing.
const noBytes = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

// diskProblems is what is wrong now with an original, and with the package that
// stands for it: only where there is nothing of either may it go.
type diskProblems struct {
	original, pkg []string
	// seen is the original as it was read, nil where it couldn't be opened
	seen os.FileInfo
	// chain is what the full check of the package's chain answered, nil where
	// it holds or was not come to
	chain error
	// differs is set where the original was read whole and is another file
	// than the one that was read before
	differs bool
}

func (d diskProblems) none() bool { return len(d.original) == 0 && len(d.pkg) == 0 && d.seen != nil }

// words say it to a person: what exactly is wrong is for the service's log
// (diskProblems.all).
func (d diskProblems) words() string {
	var out []string
	if len(d.original) > 0 || d.seen == nil {
		out = append(out, "original on the disk: not the file that was read")
	}
	if len(d.pkg) > 0 {
		out = append(out, "package on the disk: not whole")
	}
	return strings.Join(out, "; ")
}

func (d diskProblems) all() string { return strings.Join(slices.Concat(d.original, d.pkg), "; ") }

// contractDeletionProblems is the record logic's deletion_problems: original is
// the path of the file about to be deleted, sha ("sha256:<hex>") what the
// scan and the read-through the check went by say of it, folder the folder of
// the version whose package stands for it, and pkg the package record the check
// was asked with.
func contractDeletionProblems(ctx context.Context, original, sha, folder string, pkg Doc) diskProblems {
	var out diskProblems
	f := openOriginal(original)
	if f == nil {
		out.original = append(out.original, "the original can't be opened as a file")
	} else {
		defer func() { _ = f.Close() }()
		out.seen, _ = f.Stat()
		got, err := sha256Of(ctx, f)
		if err != nil || sha == "" || got != sha {
			out.original = append(out.original, "the original is not the file its scan and its read-through read")
		}
		out.differs = err == nil && sha != "" && got != sha
	}
	add := func(format string, args ...any) { out.pkg = append(out.pkg, fmt.Sprintf(format, args...)) }
	cant := func(err error) diskProblems {
		add("the package can't be read: %v", err)
		return out
	}
	links, err := linksIn(folder)
	if err != nil {
		return cant(err)
	}
	for _, rel := range links {
		add("%s is a link: what it leads to is no part of the package", rel)
	}
	version, err := readWritten(filepath.Join(folder, VersionFile), true)
	if err != nil {
		return cant(err)
	}
	kept, err := originalFilesOf(version)
	if err != nil {
		return cant(err)
	}
	if out.seen != nil {
		where, err := ofPackage(out.seen, folder, kept)
		if err != nil {
			return cant(err)
		}
		if where != "" {
			add("the file to delete is %s of the version's own folder, and no original it keeps", where)
		}
	}
	listed, err := ReadChecksums(filepath.Join(folder, SumsFile))
	if err != nil {
		return cant(err)
	}
	now, err := readWritten(filepath.Join(folder, PackageFile), true)
	if err != nil {
		return cant(err)
	}
	if pkg == nil || !contractSame(now, pkg) {
		add("package.json is not the package record the check was asked with")
	}
	if why := contractStanding(folder, now); why != "" {
		add("the package does not stand: %s", why)
	}
	// the whole chain, every file it lists read: VerifyVersion holds what
	// chain_problems does, and takes no original the version keeps in its
	// folder and its checksums list for a file of it, which keeps the original
	if chain, err := VerifyVersionContext(ctx, folder, true); err != nil {
		out.chain = err
		add("%v", err)
	} else if chain.Pending {
		add("%v", ErrChecksumsPending)
	}
	if n, ok := contractCount(pyGet(pyDict(pyGet(now, "checksums")), "files")); !ok || n != int64(len(listed)) {
		add("%s lists %d files, package.json says another number", SumsFile, len(listed))
	}
	out.pkg = append(out.pkg, filesLacking(now, listed, folder)...)
	if len(out.pkg) == 0 {
		out.pkg = append(out.pkg, playlistsShort(now, folder)...)
	}
	return out
}

// playlistsShort is the record logic's playlist_short, asked of every picture
// and sound of the package record pkg: those whose playlist lasts less long
// than the record says, and those of which it says no length above 0. A package
// that stopped half way through its film and was finished with the length of its
// original has as many segments as its record says, and is short.
func playlistsShort(pkg Doc, folder string) []string {
	var out []string
	for _, kind := range []string{"video", "audio", "audioSurround"} {
		for n, x := range pyDictsOf(pyGet(pyDict(pyGet(pkg, "renditions")), kind)) {
			ms, ok := contractNumber(pyGet(x, "durationMs"))
			dir, _ := pyGet(x, "dir").(string)
			if !ok || ms <= 0 {
				out = append(out, fmt.Sprintf("renditions.%s[%d] has no length: package.json says %s ms", kind, n, pyRepr(pyGet(x, "durationMs"))))
				continue
			}
			b, err := storage.ReadFile(filepath.Join(folder, filepath.FromSlash(dir), "playlist.m3u8"))
			if err != nil {
				out = append(out, fmt.Sprintf("the playlist of renditions.%s[%d] can't be read: %v", kind, n, err))
				continue
			}
			lasts, parts := 0.0, 0
			for _, l := range strings.Split(string(b), "\n") {
				if m := playlistLast.FindStringSubmatch(strings.Trim(l, " \t\r")); m != nil {
					f, _ := strconv.ParseFloat(m[1], 64)
					lasts, parts = lasts+f, parts+1
				}
			}
			// each duration is written to the millisecond; what they may be off
			// is rounded before it is added, as the record logic has it
			if off := 0.0005 * float64(parts); lasts+SpanSlack+float64(off) < ms/1000 {
				out = append(out, fmt.Sprintf("renditions.%s[%d] lasts %.3f s, and package.json says %s ms", kind, n, lasts,
					pyRepr(pyGet(x, "durationMs"))))
			}
		}
	}
	return out
}

// sha256Of is "sha256:<hex>" of every byte of the open file f.
func sha256Of(ctx context.Context, f *storage.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, ctxReader{ctx, bufio.NewReaderSize(f, 1<<20)}); err != nil {
		return "", err
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// openOriginal is the regular file at path, open for reading, nil where there
// is none that can be: a folder, a device, a pipe (never waited for).
func openOriginal(path string) *storage.File {
	f, err := storage.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil
	}
	return f
}

// linksIn is the record logic's links_in: the symbolic links of a version's
// folder, "." for the folder itself.
func linksIn(folder string) ([]string, error) {
	top := filepath.Clean(folder)
	fi, err := storage.Lstat(top)
	if err != nil {
		return nil, err
	}
	var out []string
	if fi.Mode()&fs.ModeSymlink != 0 {
		out = append(out, ".")
		if top, err = storage.EvalSymlinks(top); err != nil {
			return nil, err
		}
	}
	err = storage.WalkDir(top, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.Type()&fs.ModeSymlink != 0 {
			rel, _ := filepath.Rel(top, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return out, err
}

// originalFilesOf are the originals the version record keeps in its folder
// (originalFiles); an error where the list is none.
func originalFilesOf(version Doc) ([]string, error) {
	v := pyGet(version, "originalFiles")
	if !truthy(v) {
		return nil, nil
	}
	list, ok := v.([]any)
	if !ok {
		return nil, errors.New("originalFiles of version.json is no list")
	}
	return stringsOf(list), nil
}

// ofPackage is the record logic's of_package: the path, relative to a version's
// folder, by which the file original lies there, "" where it doesn't. An
// original the version keeps there itself doesn't count: it lies at the top, by
// a name of kept that is no record's.
func ofPackage(original os.FileInfo, folder string, kept []string) (where string, err error) {
	records := []string{PackageFile, VersionFile, CompleteFile, SumsFile}
	err = storage.WalkDir(folder, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(folder, path)
		if slices.Contains(kept, rel) && filepath.Base(rel) == rel && !slices.Contains(records, rel) {
			return nil
		}
		fi, err := storage.Lstat(path)
		if err != nil {
			return err
		}
		if os.SameFile(fi, original) {
			where = filepath.ToSlash(rel)
			return fs.SkipAll
		}
		return nil
	})
	return where, err
}

// mp4Box is a box of an MP4: its type, the length of its head and its own.
type mp4Box struct {
	kind         string
	head, length int64
}

// mp4Boxes is the record logic's boxes over the whole file f of size bytes, and
// where the last of them ends: the walk stops before one that is none.
func mp4Boxes(f io.ReaderAt, size int64) (out []mp4Box, end int64, err error) {
	for at := int64(0); at+8 <= size; {
		head := make([]byte, 16)
		n, err := f.ReadAt(head, at)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, 0, err
		}
		length, least := int64(binary.BigEndian.Uint32(head[:4])), int64(8)
		if length == 1 {
			least, length = 16, 0
			if long := binary.BigEndian.Uint64(head[8:16]); n == 16 && long <= math.MaxInt64 {
				length = int64(long)
			}
		}
		named := !slices.ContainsFunc(head[4:8], func(c byte) bool { return (c < 32 || c >= 127) && c != 0xa9 })
		if !named || length < least || length > size-at {
			return out, at, nil
		}
		out = append(out, mp4Box{string(head[4:8]), least, length})
		at += length
		end = at
	}
	return out, end, nil
}

// moviePart is the record logic's movie_part: whether the file at path is boxes
// of an MP4 from its first byte to its last, of each of kinds one at least that
// is not empty.
func moviePart(path string, kinds ...string) (bool, error) {
	f, err := storage.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return false, err
	}
	boxes, end, err := mp4Boxes(f, fi.Size())
	if err != nil || end != fi.Size() {
		return false, err
	}
	for _, k := range kinds {
		if !slices.ContainsFunc(boxes, func(b mp4Box) bool { return b.kind == k && b.length > b.head }) {
			return false, nil
		}
	}
	return true, nil
}

// The lines of a media playlist (playlistLacks): those that name no file and
// leave none out, an init, a duration, and the URI of a file of its own folder.
var (
	playlistLine = regexp.MustCompile(`^(#|#[^E].*|#E|#E[^X].*|#EX|#EX[^T].*|#EXT-X-(VERSION|TARGETDURATION|PLAYLIST-TYPE):.*|` +
		`#EXT-X-(DISCONTINUITY|INDEPENDENT-SEGMENTS|MEDIA-SEQUENCE:0))$`)
	playlistInit = regexp.MustCompile(`^#EXT-X-MAP:URI="([^"]*)"$`)
	playlistLast = regexp.MustCompile(`^#EXTINF:([0-9]+(\.[0-9]+)?)(,.*)?$`)
	playlistURI  = regexp.MustCompile(`^[^/\\:?#%]+$`)
)

// playlistLacks is the record logic's playlist_lacks: why the media playlist of
// a rendition's folder dir (relative to the version's folder) is not that of a
// whole one, "" where it is. Of a picture or a sound segments is how many the
// record says there are, nil of a subtitle.
func playlistLacks(folder, dir string, listed map[string]string, segments *int64) (string, error) {
	name := dir + "/playlist.m3u8"
	there := func(path string) bool { d, ok := listed[path]; return ok && d != noBytes }
	if !there(name) {
		return "has no playlist.m3u8 its checksums list", nil
	}
	b, err := storage.ReadFile(filepath.Join(folder, filepath.FromSlash(name)))
	if err != nil {
		return "", err
	}
	if !utf8.Valid(b) {
		return "", fmt.Errorf("%s is no text", name)
	}
	var lines []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.Trim(l, " \t\r"); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) < 2 || lines[0] != "#EXTM3U" || lines[len(lines)-1] != "#EXT-X-ENDLIST" {
		return "has a playlist without a beginning or an end", nil
	}
	var parts, inits []string
	order := ""
	for _, l := range lines[1 : len(lines)-1] {
		init, last := playlistInit.FindStringSubmatch(l), playlistLast.FindStringSubmatch(l)
		switch {
		case l[0] != '#':
			parts = append(parts, l)
			order += "s"
		case init != nil:
			inits = append(inits, init[1])
			order += "i"
		case last != nil && overZero(last[1]):
			order += "d"
		case !playlistLine.MatchString(l):
			return fmt.Sprintf("has a playlist with the line %.80q, which no whole one has", l), nil
		}
	}
	others := map[string]bool{}
	for _, p := range parts {
		others[p] = true
	}
	if len(parts) == 0 || len(others) != len(parts) || strings.ReplaceAll(order, "i", "") != strings.Repeat("ds", len(parts)) {
		return fmt.Sprintf("has a playlist of %d segments, %d of them others, without a duration before each", len(parts),
			len(others)), nil
	}
	for _, uri := range slices.Concat(parts, inits) {
		if !playlistURI.MatchString(uri) || !there(dir+"/"+uri) {
			return fmt.Sprintf("has a playlist that names %q, which is no file of it its checksums list, or an empty one", uri), nil
		}
	}
	if segments == nil {
		return "", nil
	}
	if int64(len(parts)) != *segments || order[0] != 'i' {
		return fmt.Sprintf("has a playlist of %d segments, %d inits among them, and its record says %d", len(parts), len(inits),
			*segments), nil
	}
	for i, uri := range slices.Concat(inits, parts) {
		kinds := []string{"moof", "mdat"}
		if i < len(inits) {
			kinds = []string{"moov"}
		}
		if ok, err := moviePart(filepath.Join(folder, filepath.FromSlash(dir), uri), kinds...); err != nil {
			return "", err
		} else if !ok {
			return fmt.Sprintf("has %q, which is no whole part of a movie", uri), nil
		}
	}
	return "", nil
}

func overZero(digits string) bool {
	f, err := strconv.ParseFloat(digits, 64)
	return err == nil && f > 0
}

// filesLacking is the record logic's files_lacking: what the package record
// names that the checksums beside it (listed) don't hold. folder is where they
// lie.
func filesLacking(pkg Doc, listed map[string]string, folder string) []string {
	var out []string
	taken := map[string]bool{}
	take := func(what, path string) {
		if taken[path] {
			out = append(out, fmt.Sprintf("%s, %q, is another's too", what, path))
		}
		taken[path] = true
	}
	rows := func(of Doc, key, what string) []Doc {
		v := pyGet(of, key)
		if v == nil {
			return nil
		}
		list, ok := v.([]any)
		if !ok || slices.ContainsFunc(list, func(x any) bool { _, ok := x.(Doc); return !ok }) {
			out = append(out, what+" of package.json can't be read")
			return nil
		}
		return pyDictsOf(v)
	}
	need := func(what string, v any, empty bool) {
		path, ok := v.(string)
		if digest, there := listed[path]; !ok || !there || digest == noBytes && !empty {
			out = append(out, fmt.Sprintf("%s, %s, is no file its checksums list, or an empty one", what, pyRepr(v)))
			return
		}
		take(what, path)
	}
	needFolder := func(what string, v any, segments *int64) {
		path, ok := v.(string)
		why := "is none"
		if ok && path != "" {
			var err error
			if why, err = playlistLacks(folder, path, listed, segments); err != nil {
				why = "can't be read: " + err.Error()
			}
		}
		if why != "" {
			out = append(out, fmt.Sprintf("%s, %s, %s", what, pyRepr(v), why))
			return
		}
		take(what, path)
	}
	ren, _ := pyGet(pkg, "renditions").(Doc)
	if !truthy(pyGet(ren, "video")) {
		out = append(out, "package.json names no video rendition")
	}
	for _, kind := range []string{"video", "audio", "audioSurround"} {
		for n, x := range rows(ren, kind, "renditions."+kind) {
			segments, _ := contractCount(pyGet(x, "segments"))
			needFolder(fmt.Sprintf("the folder of renditions.%s[%d]", kind, n), pyGet(x, "dir"), &segments)
		}
	}
	for n, x := range rows(pkg, "subtitles", "subtitles") {
		path := pyGet(x, "path")
		need(fmt.Sprintf("the file of subtitles[%d]", n), path, true)
		if pyGet(x, "format") == "vobsub" {
			var pictures any
			if p, ok := path.(string); ok {
				pictures = strings.TrimSuffix(p, pyExt(p)) + ".sub"
			}
			need(fmt.Sprintf("the pictures of subtitles[%d]", n), pictures, true)
		}
		if s := pyGet(x, "styled"); s != nil {
			need(fmt.Sprintf("the script of subtitles[%d]", n), pyGet(pyDict(s), "path"), false)
		}
		if h := pyGet(x, "hls"); h != nil {
			needFolder(fmt.Sprintf("the rendition of subtitles[%d]", n), h, nil)
		}
	}
	for n, x := range rows(pkg, "fonts", "fonts") {
		need(fmt.Sprintf("the file of fonts[%d]", n), pyGet(x, "path"), false)
	}
	for n, x := range rows(pkg, "trailers", "trailers") {
		need(fmt.Sprintf("the manifest of trailers[%d]", n), pyGet(x, "manifestPath"), false)
	}
	for _, of := range [][3]string{{"hls", "master", "the master playlist"}, {"trickplay", "vttPath", "the thumbnails"}} {
		if v := pyGet(pkg, of[0]); v != nil {
			need(of[2], pyGet(pyDict(v), of[1]), false)
		}
	}
	return out
}

// pyExt is the extension of the path p as Python's os.path.splitext gives it:
// none of a name that begins with its only dots.
func pyExt(p string) string {
	base := p[strings.LastIndexByte(p, '/')+1:]
	i := strings.LastIndexByte(base, '.')
	if i < 0 || strings.Trim(base[:i], ".") == "" {
		return ""
	}
	return base[i:]
}
