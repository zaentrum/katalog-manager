package itemactions

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/zaentrum/katalog-manager/internal/library"
)

// What the workers and the catalog write into the folders of a title, by the
// names their code gives: the transcoder its handoff, the packager its package
// and, in the record, both the folder of a title. Every other file is one that
// may be an original, however it is named: what a worker comes to write under
// another name keeps its folder until it is listed here.

// folderLayout says which of the three a folder is.
type folderLayout int

const (
	handoffLayout folderLayout = iota // a transcoder's handoff
	storeLayout                       // a package in the package store
	recordLayout                      // a title's folder in the record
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
	titleFile = regexp.MustCompile(`^(item\.json|metadata\.json|metadata/[0-9a-f]{64}\.(jpg|png|webp)` +
		`|events/[^/]+/(event\.json|checksums\.sha256)` +
		`|sources/[^/]+/(source\.json|ffprobe\.json|checksums\.sha256|subtitle-[0-9]+(\.[a-z0-9-]+)*\.(srt|vtt|ass|ssa)|\.copy(-[0-9]+)?))$`)
	// A subtitle file a source's record holds a copy of, which no worker makes
	// again once the source is gone.
	sourceSubtitle = regexp.MustCompile(`^(episodes/[^/]+/)?sources/[^/]+/subtitle-[^/]+$`)

	versionFile = regexp.MustCompile(`^versions/[^/]+/(.+)$`)
	extraFile   = regexp.MustCompile(`^extras/[^/]+/(.+)$`)
	episodeFile = regexp.MustCompile(`^episodes/[^/]+/(.+)$`)

	// An entry of a package the packager replaced keeps for a while, and what
	// is being written: the packager's, the catalog's.
	replacedName = regexp.MustCompile(`\.old-[0-9]{8}T[0-9]{6}\.[0-9]{6}Z$`)
	catalogTemp  = regexp.MustCompile(`^\.(.+)\.tmp-[0-9a-f]{8}$`)
)

// isAttached reports whether rel, in a package's folder, is a subtitle
// attached to it, which no worker makes again.
func isAttached(rel string) bool {
	_, ok := library.AttachedSum(filepath.Base(rel))
	return ok && filepath.Base(filepath.Dir(rel)) == "subs"
}

// notAWorkers reports whether the file at rel, a slash path, in a folder of the
// layout has no name a worker or the catalog gives: it may be an original. A
// file operating systems drop into a shared folder is none.
func notAWorkers(l folderLayout, rel string) bool {
	parts := strings.Split(rel, "/")
	last := len(parts) - 1
	if library.IsArtefact(parts[last]) {
		return false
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
	if l == storeLayout {
		return !inPackage(rel)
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
		in == filepath.Join(library.PathsOf(s.cfg).Work, library.WorkInbox)
}

// handoffKeeps says why the handoff dir stays: a file in it may be an original,
// or it cannot be read whole. "" for one that goes, and for a folder that is no
// handoff.
func (r *removal) handoffKeeps(dir spot) string {
	if !r.s.isHandoff(dir.path) {
		return ""
	}
	said := func(real string) string { return dir.path + strings.TrimPrefix(real, dir.real) }
	switch file, unread := firstForeign(dir.real); {
	case file != "":
		return fmt.Sprintf("the file %s may be an original: %s stays", said(file), dir.path)
	case unread != "":
		return fmt.Sprintf("%s could not be read, and may hold an original: %s stays", said(unread), dir.path)
	}
	return ""
}

// firstForeign is the first file in the handoff dir that may be an original,
// and unread the first path there that cannot be read; "" for none. No link is
// followed, and one is no file.
func firstForeign(dir string) (file, unread string) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if !notThere(err) && unread == "" {
				unread = path
			}
			return nil
		}
		if !d.Type().IsRegular() || file != "" {
			return nil
		}
		if rel, err := filepath.Rel(dir, path); err != nil || notAWorkers(handoffLayout, filepath.ToSlash(rel)) {
			file = path
		}
		return nil
	})
	return file, unread
}
