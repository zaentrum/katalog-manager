package itemactions

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// What the workers and the catalog write into the folders of a title, by the
// names their code gives: the transcoder its handoff, the packager its package
// and, in the record, both the folder of a title. Every other file is one that
// may be an original, however it is named: what a worker comes to write under
// another name keeps its folder until it is listed here.

// folderLayout says which of them a folder is.
type folderLayout int

const (
	handoffLayout folderLayout = iota // a transcoder's handoff
	storeLayout                       // a package in the package store
	recordLayout                      // a title's folder in the record
	extraLayout                       // an extra's folder in the record
	stagingLayout                     // the folder the packager builds a version or an extra in
)

var (
	// The encodes and their record, in the handoff or in one of the two folders
	// a run keeps in it: a file has .partial until it is whole. The hidden file
	// is how the transcoder tries that the storage takes one.
	handoffFile = regexp.MustCompile(`^(((first|again)/)?(prepared\.mkv|v[0-9]+\.mkv|renditions\.json)(\.partial)?|(.*/)?\.transcoder-[^/]*)$`)

	// A package: the folder of one in the package store, and a version's and an
	// extra's in the record. .next is the next one being built.
	packageFile = regexp.MustCompile(`^(\.next/)?(manifest\.json|\.complete|\.failed|\.packaging` +
		`|hls/(master\.m3u8|\.shaka-master\.m3u8)` +
		`|hls/[vas][0-9]+/(init\.mp4|seg-[0-9]{5,}\.(m4s|vtt)|playlist\.m3u8|iframes\.m3u8|\.shaka-master\.m3u8)` +
		`|subs/[0-9]+\.(vtt|ass|sup|idx|sub|dvb)|subs/fonts/[0-9]+\.[a-z0-9]+` +
		`|trickplay/(sprite-[0-9]{4}\.jpg|thumbnails\.vtt))$`)

	// A title's folder in the record, beside its versions and extras.
	titleFile = regexp.MustCompile(`^(item\.json|checksums\.sha256|metadata\.json|metadata/[0-9a-f]{64}\.(jpg|png|webp)` +
		`|events/[^/]+/(event\.json|checksums\.sha256)` +
		`|sources/[^/]+/(source\.json|ffprobe\.json|checksums\.sha256|subtitle-[0-9]+(\.[a-z0-9-]+)*\.(srt|vtt|ass|ssa)|\.copy(-[0-9]+)?))$`)
	// A subtitle file a source's record holds a copy of, which no worker makes
	// again once the source is gone.
	sourceSubtitle = regexp.MustCompile(`^(episodes/[^/]+/)?sources/[^/]+/subtitle-[^/]+$`)

	versionFile = regexp.MustCompile(`^versions/[^/]+/(.+)$`)
	extraFile   = regexp.MustCompile(`^extras/[^/]+/(.+)$`)
	episodeFile = regexp.MustCompile(`^episodes/[^/]+/(.+)$`)

	// The packager's notes of its run beside what it builds, and the folders it
	// builds: each becomes a folder of the title's in the record. One of a run
	// that ended is put aside under its name with library.StagedEnded while it
	// is taken apart.
	stagingFile   = regexp.MustCompile(`^\.(packaging|original)$`)
	stagingFolder = regexp.MustCompile(`^(version|extra|source)(?:\.ended)?/`)

	// An entry of a package the packager replaced keeps for a while, and what
	// is being written: the packager's, the catalog's.
	replacedName = regexp.MustCompile(`\.old-[0-9]{8}T[0-9]{6}\.[0-9]{6}Z$`)
	catalogTemp  = regexp.MustCompile(`^\.(.+)\.tmp-[0-9a-f]{8}$`)

	// A film, a sound or a subtitle, by the extension: what the scanner and the
	// extras take in, and what else such files are called.
	mediaName = regexp.MustCompile(`(?i)\.(3g2|3gp|asf|avi|divx|f4v|flv|img|iso|m2ts|m2v|m4s|m4v|mk3d|mkv|mov|mp4|mpe?g|mts|mxf|ogm|ogv|rm|rmvb|ts|vob|webm|wmv` +
		`|aac|ac3|aiff?|alac|ape|dts|dtshd|eac3|flac|m4a|m4b|mka|mp2|mp3|oga|ogg|opus|thd|truehd|wav|wma|wv` +
		`|ass|dvb|idx|mks|smi|srt|ssa|sub|sup|ttml|vtt)(\.part(ial)?)?$`)
)

// isAttached reports whether rel, in a package's folder, is a subtitle
// attached to it, which no worker makes again.
func isAttached(rel string) bool {
	_, ok := library.AttachedSum(filepath.Base(rel))
	return ok && filepath.Base(filepath.Dir(rel)) == "subs"
}

// notAWorkers reports whether the file at rel, a slash path, in a folder of the
// layout has no name a worker or the catalog gives: it may be an original. A
// file operating systems and NAS software drop into a shared folder is none, nor
// what they keep in a folder of theirs, but for a film, a sound or a subtitle
// there by its extension (mediaName).
func notAWorkers(l folderLayout, rel string) bool {
	parts := strings.Split(rel, "/")
	last := len(parts) - 1
	if library.IsArtefact(parts[last]) {
		return false
	}
	if slices.ContainsFunc(parts[:last], library.IsArtefact) {
		return mediaName.MatchString(parts[last])
	}
	if l == handoffLayout {
		return !handoffFile.MatchString(rel)
	}
	for i := range parts {
		parts[i] = replacedName.ReplaceAllString(parts[i], "")
	}
	if m := catalogTemp.FindStringSubmatch(parts[last]); m != nil {
		parts[last] = m[1]
	} else {
		parts[last] = strings.TrimSuffix(parts[last], ".tmp")
	}
	rel = strings.Join(parts, "/")
	switch l {
	case storeLayout:
		return !inPackage(rel)
	case extraLayout:
		return !inTitle("extras/x/" + rel)
	case stagingLayout:
		return !stagingFile.MatchString(rel) && !(stagingFolder.MatchString(rel) && inTitle(stagingFolder.ReplaceAllString(rel, "${1}s/x/")))
	}
	if m := episodeFile.FindStringSubmatch(rel); m != nil {
		rel = m[1]
	}
	return !inTitle(rel)
}

// inPackage reports whether rel is a file of a package.
func inPackage(rel string) bool {
	return packageFile.MatchString(rel) || isAttached(rel)
}

// inTitle reports whether rel is a file of a title's folder in the record.
func inTitle(rel string) bool {
	if titleFile.MatchString(rel) {
		return true
	}
	record := library.VersionFile
	m := versionFile.FindStringSubmatch(rel)
	if m == nil {
		record, m = library.ExtraFile, extraFile.FindStringSubmatch(rel)
	}
	if m == nil {
		return false
	}
	switch m[1] {
	case record, library.SumsFile, library.PackageFile, library.CompleteFile:
		return true
	}
	return inPackage(m[1])
}

// isHandoff reports whether dir is a handoff's folder, one in an inbox.
func (s *Service) isHandoff(dir string) bool {
	in := filepath.Dir(dir)
	return s.cfg.PackagesRoot != "" && in == filepath.Join(s.cfg.PackagesRoot, "_inbox") ||
		in == library.PathsOf(s.cfg).Holding(dir).InboxTop()
}

// layoutOf is what the folder dir of a title is, by where it lies.
func (s *Service) layoutOf(dir string) folderLayout {
	p := library.PathsOf(s.cfg).Holding(dir)
	switch in := filepath.Dir(dir); {
	case s.isHandoff(dir):
		return handoffLayout
	case in == p.StagingTop():
		return stagingLayout
	case inRecord(p, dir) && filepath.Base(in) == "extras":
		return extraLayout
	case inRecord(p, dir):
		return recordLayout
	}
	return storeLayout
}
