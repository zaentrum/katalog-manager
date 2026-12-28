package rest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/zaentrum/katalog-manager/internal/languages"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// subtitleFileSuffixes are the subtitle files the packager takes, by their
// extension; maxSubtitleFileBytes is the most one may hold, as the packager
// reads a file whole and takes a larger one for no subtitle file.
var subtitleFileSuffixes = map[string]bool{".srt": true, ".vtt": true, ".ass": true, ".ssa": true}

const maxSubtitleFileBytes = 50 << 20

// statSubtitle looks at a subtitle file; a test has a look fail.
var statSubtitle = storage.Stat

// outOfReach is a file, a subtitle file or the record of its copies, that is
// needed to tell a title's subtitle files, and cannot be looked at now.
type outOfReach struct {
	path string
	err  error
}

// Error names the file, and why it cannot be read: neither says where it lies,
// which is the log's (where).
func (e *outOfReach) Error() string {
	why := e.err
	if away := (*library.Away)(nil); errors.As(why, &away) {
		why = errors.New("its disk is not mounted, it seems")
	} else if at := (*fs.PathError)(nil); errors.As(why, &at) {
		why = at.Err
	}
	return "the title's subtitle files cannot be told while " + filepath.Base(e.path) + " cannot be read: " + why.Error()
}
func (e *outOfReach) where() string { return e.path + ": " + e.err.Error() }
func (e *outOfReach) Unwrap() error { return e.err }

// whereOf is err for the log: with the whole path of a file out of reach.
func whereOf(err error) string {
	if away := (*outOfReach)(nil); errors.As(err, &away) {
		return away.where()
	}
	return err.Error()
}

// status is what the worker that asked is answered: 503, which it asks again as
// long as it takes, as a share that is away comes back; but 500, after which it
// fails the step in the end, for a file that this service may not read, as no
// wait mends that.
func (e *outOfReach) status() int {
	if errors.Is(e.err, fs.ErrPermission) {
		return http.StatusInternalServerError
	}
	return http.StatusServiceUnavailable
}

// itemSubtitles are the subtitle files the catalog has rows for beside an item's
// source: those the packager is told of, and the names of those it is not.
type itemSubtitles struct {
	files   []subtitleFile
	leftOut []string
}

// subtitleFilesOf are the subtitle files beside the item's source, at source,
// by path, as the packager takes them: the item's subtitles that are no
// package's (sidecarSubtitle), each at an absolute path in the source's
// folder or below it, a .srt, .vtt, .ass or .ssa file of at most 50 MB. One
// that is not there, and one that cannot be looked at, is told all the same: the
// packager asks for it again, waits for it, or names it in its step. One that is
// none of these is left out, and named (leftOut).
//
// With the v2 layout an original in its version's folder has its subtitle files
// in its source's record: the item's rows of a file a copy there holds the
// bytes of are its subtitle files (sidecarCopies), each named by that copy, in
// the order of the files the rows point at. One whose bytes cannot be read has
// no copy to be told by: the answer is an outOfReach, as it is for one that is
// not there while its disk may be away (mayBeAway). One that is gone, or of which
// the record keeps no copy, is left out, and named.
func (h *Handlers) subtitleFilesOf(ctx context.Context, itemID, source string, v2 bool) (itemSubtitles, error) {
	var out itemSubtitles
	if strings.TrimSpace(source) == "" {
		return out, nil
	}
	folder := filepath.Dir(filepath.Clean(source))
	var copies *sidecarCopies
	if v2 {
		var err error
		if copies, err = h.sidecarCopiesOf(ctx, itemID, source); err != nil {
			return out, err
		}
	}
	root, err := h.packageRootFor(ctx, itemID)
	if err != nil {
		return out, err
	}
	rows, err := h.d.Store.Pool().Query(ctx, `SELECT id, path, COALESCE(lang, ''), COALESCE(label, '')
		FROM com_nalet_katalog_subtitleassets WHERE item_id = $1`, itemID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	leftOut := func(path string) { out.leftOut = append(out.leftOut, filepath.Base(path)) }
	for rows.Next() {
		var id, path, lang, label string
		if err := rows.Scan(&id, &path, &lang, &label); err != nil {
			return out, err
		}
		path = filepath.Clean(path)
		inPlace := copies == nil && underRoot(folder, path)
		if !h.sidecarSubtitle(path, root) || !inPlace && h.paths().InRecord(path) {
			continue // a package's, or a copy or a rendition, which the row points at once the original is retired
		}
		if !filepath.IsAbs(path) || copies == nil && !inPlace || !subtitleFileSuffixes[strings.ToLower(filepath.Ext(path))] {
			leftOut(path)
			continue
		}
		switch fi, err := statSubtitle(path); {
		case errors.Is(err, syscall.ELOOP), errors.Is(err, syscall.ENAMETOOLONG),
			err == nil && (!fi.Mode().IsRegular() || fi.Size() > maxSubtitleFileBytes):
			leftOut(path)
			continue
		case err != nil && copies != nil && !library.NotThere(err):
			return out, &outOfReach{path, err}
		}
		out.files = append(out.files, subtitleFile{ID: id, Path: path, Language: languages.ISO6392(lang), Label: strings.TrimSpace(label)})
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	sort.Slice(out.files, func(i, j int) bool { return out.files[i].Path < out.files[j].Path })
	if copies != nil {
		kept := out.files[:0]
		for _, f := range out.files {
			c, err := copies.of(f.Path)
			if library.NotThere(err) {
				if err, failed := h.mayBeAway(ctx, f.Path); failed != nil {
					return out, failed
				} else if err != nil {
					return out, &outOfReach{f.Path, err}
				}
			} else if record := (*outOfReach)(nil); errors.As(err, &record) {
				return out, record
			} else if err != nil {
				return out, &outOfReach{f.Path, err}
			}
			if c == "" {
				leftOut(f.Path)
				continue
			}
			f.Path = c
			kept = append(kept, f)
		}
		out.files = kept
	}
	sort.Strings(out.leftOut)
	return out, nil
}

// mayBeAway is why the subtitle file at path, which is not there, may be out of
// reach and not gone, nil when it is gone. A folder below one the catalog's
// files lie in, the media root, the arrivals or a library's, that is there and
// empty was emptied, by who removed the last file in it: the disk is there. The
// folder the files lie in may be a disk's own, and empty while that is away
// (library.EndOf), or missing. failed says that it could not be asked.
func (h *Handlers) mayBeAway(ctx context.Context, path string) (why, failed error) {
	added, err := h.folders(ctx)
	if err != nil {
		return nil, err
	}
	if name := library.UnmountedOf(added, path); name != "" {
		return &library.Away{Why: "the volume of the library's folder " + name + " is not mounted"}, nil
	}
	p, root := h.paths().Holding(path), ""
	for _, dir := range append(library.FolderDirs(added), h.d.Cfg.NFSRoot, p.Root, p.Work, p.Arrivals, p.Extras) {
		if library.Within(dir, path) && len(dir) > len(root) {
			root = dir
		}
	}
	if root != "" {
		if _, err := storage.Stat(root); library.NotThere(err) {
			return &library.Away{Why: "the folder " + root + " is not there"}, nil
		}
	}
	last := filepath.Dir(path)
	fi, err := storage.Lstat(last)
	for library.NotThere(err) && last != filepath.Dir(last) {
		last = filepath.Dir(last)
		fi, err = storage.Lstat(last)
	}
	if err == nil && fi.IsDir() && library.Within(root, last) {
		return nil, nil
	}
	_, why = library.EndOf(path, nil)
	return why, nil
}

// packagersTurn reports whether the packager is the worker that asks for the
// item's record, as far as its steps tell: it takes an item in, or packages it
// once its transcode has ended, and leaves every other. The analyzer and the
// transcoder, which ask before that, read no subtitle file. A title with no
// step is no packager's, nor one taken in after its package failed until that
// is enqueued again. Where the service may not read the file (mayNotRead),
// those two count as the packager's: its lookup fails and the title with it
// after its time, where a record without its files would have a packager wait
// without end.
func (h *Handlers) packagersTurn(ctx context.Context, itemID string, mayNotRead bool) (bool, error) {
	var turn bool
	err := h.d.Store.Pool().QueryRow(ctx, `SELECT COALESCE(bool_or(step = 'takein' AND NOT ended), false)
			OR NOT COALESCE(bool_or(step = 'package' AND ended OR step = 'transcode' AND NOT ended), false)
			AND ($2::boolean OR count(*) > 0
				AND NOT (COALESCE(bool_or(step = 'takein' AND ended), false) AND COALESCE(bool_or(step = 'package' AND status = 'failed'), false)))
		FROM (SELECT step, status, status IN ('done', 'skipped', 'not_applicable') AS ended
			FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1) s`, itemID, mayNotRead).Scan(&turn)
	return turn, err
}

// subsMissing is what the packager's details of a step name the subtitle files
// by that it did not find, last of all; subsLeftOut names those the catalog
// did not tell it of, and is subsUnknown when that cannot be told.
const (
	subsMissing = " subs_missing="
	subsLeftOut = " subs_left_out="
	subsUnknown = "unknown"
)

// namingLeftOut are the details of a step that made a package, or took an
// original in, with the names of the subtitle files the packager was not told
// of (subtitleFilesOf): before those it names itself, each file once; or that
// they are unknown, when they cannot be told now. The details are as they were
// for a step that did not end, or when there are none.
func (h *Handlers) namingLeftOut(ctx context.Context, itemID, step, status string, details *string) *string {
	if status != processing.StatusDone || step != "package" && step != processing.StepTakeIn {
		return details
	}
	names, err := h.subtitlesLeftOut(ctx, itemID)
	if err != nil {
		log.Printf("putStep: which subtitle files of %s its package lacks could not be read: %s", itemID, whereOf(err))
		names = []string{subsUnknown}
	}
	said := ""
	if details != nil {
		said = *details
	}
	before, missing, any := strings.Cut(said, subsMissing)
	names = slices.DeleteFunc(names, func(n string) bool { return any && slices.Contains(strings.Split(missing, ","), n) })
	if len(names) == 0 {
		return details
	}
	said = before + subsLeftOut + strings.Join(names, ",")
	if any {
		said += subsMissing + missing
	}
	said = strings.TrimSpace(said)
	return &said
}

func (h *Handlers) subtitlesLeftOut(ctx context.Context, itemID string) ([]string, error) {
	var source string
	if err := h.d.Store.Pool().QueryRow(ctx, `SELECT COALESCE((SELECT path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND isprimary = true LIMIT 1), '')`, itemID).Scan(&source); err != nil {
		return nil, err
	}
	set, err := h.settings(ctx)
	if err != nil {
		return nil, fmt.Errorf("the library's settings: %w", err)
	}
	s, err := h.subtitleFilesOf(ctx, itemID, source, set.V2())
	return s.leftOut, err
}
