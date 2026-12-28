package library

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// A title's original lives in the library from its first version on, in that
// version's folder: versions/<versionId>/original.<ext> (names.go), from
// where the retire job deletes it after packaging. katalog-manager decides
// what a run of the packager does with the source it works on (the worker
// record's build.mode):
//   - establish: the source has no version yet, and the pipeline packages it:
//     its first version, the package and the original renamed into the
//     version's folder together;
//   - takein: the source has no version yet and gets no package now (its
//     transcode was refused, its transcode or its package failed with no
//     attempt left, an admin took it in): a version of its original alone,
//     taken (VersionTaken), from which the title plays as a title without a
//     package does;
//   - add: the source's version holds its original alone (taken): the
//     package is added to that folder, and the version is complete;
//   - repackage: the title has a packaged version of the source: a new
//     version, its package alone, the original staying where it is (in an
//     older version's folder, or where it arrived).
const (
	ModeEstablish = "establish"
	ModeTakeIn    = "takein"
	ModeAdd       = "add"
	ModeRepackage = "repackage"
)

// RunOf decides the mode of a run of the packager on the source s; takeIn
// says the run takes the title in (its step takein waits or runs). For add
// it answers the version taken in, the one whose folder holds the original.
func RunOf(ctx context.Context, q Querier, s *Source, takeIn bool) (string, *Version, error) {
	versions, err := VersionsOf(ctx, q, s.ItemID)
	if err != nil {
		return "", nil, err
	}
	var taken *Version
	established := false
	for _, v := range versions {
		if !slices.Contains(v.SourceIDs, s.ID) {
			continue
		}
		switch v.State {
		case VersionTaken:
			if taken == nil || (v.Dir != nil && s.ArrivalPath != nil && filepath.Dir(*s.ArrivalPath) == filepath.Clean(*v.Dir)) {
				taken = v
			}
			established = true
		case VersionComplete, VersionSuperseded:
			established = true
		}
	}
	switch {
	case taken != nil:
		return ModeAdd, taken, nil
	case established:
		return ModeRepackage, nil, nil
	case takeIn:
		return ModeTakeIn, nil, nil
	}
	return ModeEstablish, nil, nil
}

// TakenOf is the version taken in of the source s, whose folder holds its
// original alone: the one a run adds its package to; nil when it has none.
func TakenOf(ctx context.Context, q Querier, s *Source) (*Version, error) {
	mode, v, err := RunOf(ctx, q, s, false)
	if err != nil || mode != ModeAdd {
		return nil, err
	}
	return v, nil
}

// VersionFolderOf says whether path lies directly in a version folder of the
// item folder itemDir (versions/<versionId>/), and of which version.
func VersionFolderOf(itemDir, path string) (string, bool) {
	dir := filepath.Dir(filepath.Clean(path))
	if itemDir == "" || filepath.Dir(dir) != filepath.Join(filepath.Clean(itemDir), "versions") || !ValidID(filepath.Base(dir)) {
		return "", false
	}
	return filepath.Base(dir), true
}

// versionRecords are the files a version's folder holds beside its
// package's folders: its record and its chain.
var versionRecords = map[string]bool{VersionFile: true, SumsFile: true, PackageFile: true, CompleteFile: true}

// MayBeOriginals lists the files of the version folder dir that may be an
// original, by name: those beside its record, its chain and its package's
// folders, whatever they are named (a file operating systems drop there
// aside); none when it is not there.
func MayBeOriginals(dir string) ([]string, error) {
	entries, err := storage.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && !versionRecords[e.Name()] && !IsArtefact(e.Name()) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// UnrecordedOriginal finds the original of the source s where a run left it
// and the catalog does not know it yet: in a version's folder of the item
// folder itemDir whose version is not recorded (one being built, or one the
// catalog does not hold: a run placed it and its handover was not taken), a
// file there of the source's size and quick hash. It answers its path, ""
// when there is none, or the source has no quick hash to tell it by.
func UnrecordedOriginal(ctx context.Context, q Querier, itemDir string, s *Source) (string, error) {
	return unrecordedOriginal(itemDir, s, func() ([]*Version, error) { return VersionsOf(ctx, q, s.ItemID) })
}

// UnrecordedOriginalAmong is UnrecordedOriginal with the item's versions asked
// before, for a look that may not ask the database: it reads the disk alone.
func UnrecordedOriginalAmong(itemDir string, s *Source, versions []*Version) (string, error) {
	return unrecordedOriginal(itemDir, s, func() ([]*Version, error) { return versions, nil })
}

func unrecordedOriginal(itemDir string, s *Source, versionsOf func() ([]*Version, error)) (string, error) {
	if s == nil || s.QH1 == nil || itemDir == "" {
		return "", nil
	}
	entries, err := storage.ReadDir(filepath.Join(itemDir, "versions"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	versions, err := versionsOf()
	if err != nil {
		return "", err
	}
	recorded := map[string]bool{}
	for _, v := range versions {
		if v.State != VersionBuilding {
			recorded[v.ID] = true
		}
	}
	for _, e := range entries {
		if !e.IsDir() || !ValidID(e.Name()) || recorded[e.Name()] {
			continue
		}
		dir := filepath.Join(itemDir, "versions", e.Name())
		names, err := MayBeOriginals(dir)
		if err != nil {
			return "", err
		}
		for _, n := range names {
			path := filepath.Join(dir, n)
			if fi, err := storage.Lstat(path); err != nil || !fi.Mode().IsRegular() || fi.Size() != s.SizeBytes {
				continue
			}
			if _, qh1, err := QH1(path); err == nil && qh1 == *s.QH1 {
				return path, nil
			}
		}
	}
	return "", nil
}

// StagedVersion is the folder a run of the packager builds the version's in,
// in its staging folder; the run's note of the original it moves in there
// (originalNote) lies beside it. StagedEnded ends the name a folder of a run
// that has ended has while the packager takes it apart.
const (
	StagedVersion = "version"
	StagedEnded   = ".ended"
	originalNote  = ".original"
)

// StagedVersions are the folders of a staging folder in which a run's original
// may lie, in the order they are looked in: the one it builds its version in,
// and that one put aside, the run having ended.
var StagedVersions = []string{StagedVersion, StagedVersion + StagedEnded}

// StagedOriginal finds the original of the source s, which arrived at arrival,
// where a run of the packager moved it and its version was not placed yet: in
// the staging folder of a version of its item, by the run's note of where it
// came from, or by its size and quick hash. It answers its path, "" when there
// is none, or a file there is not known to be it.
func (p Paths) StagedOriginal(ctx context.Context, q Querier, s *Source, arrival string) (string, error) {
	versions, err := VersionsOf(ctx, q, s.ItemID)
	if err != nil {
		return "", err
	}
	if p, err = p.OfTitle(ctx, q, s.ItemID); err != nil {
		return "", err
	}
	for _, v := range versions {
		staging := p.StagingDir(v.ID)
		if !ValidID(v.ID) || !Within(p.Root, staging) {
			continue
		}
		if found, err := StagedOriginalIn(staging, staging, s, arrival); err != nil || found != "" {
			return found, err
		}
	}
	return "", nil
}

// StagedOriginalIn is StagedOriginal of the one staging folder whose place is
// place, looked at in dir, where it is: in each of StagedVersions. The note
// may name a file in the other of them than it lies in, a folder being put
// aside with what it holds after the note is written; it says nothing of a
// file while another lies where it names it.
func StagedOriginalIn(dir, place string, s *Source, arrival string) (string, error) {
	var note struct{ From, To string }
	if b, err := storage.ReadFile(filepath.Join(dir, originalNote)); err == nil {
		_ = json.Unmarshal(b, &note) // one that cannot be read says nothing
	}
	for _, folder := range StagedVersions {
		names, err := MayBeOriginals(filepath.Join(dir, folder))
		if err != nil {
			return "", err
		}
		for _, n := range names {
			path := filepath.Join(dir, folder, n)
			fi, err := storage.Lstat(path)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			noted := slices.ContainsFunc(StagedVersions, func(in string) bool {
				if note.To != filepath.Join(place, in, n) {
					return false
				}
				_, err := storage.Lstat(filepath.Join(dir, in, n))
				return in == folder || NotThere(err)
			})
			if noted && note.From != "" && filepath.Clean(note.From) == filepath.Clean(arrival) {
				return path, nil
			}
			if s.QH1 == nil || fi.Size() != s.SizeBytes {
				continue
			}
			if _, qh1, err := QH1(path); err == nil && qh1 == *s.QH1 {
				return path, nil
			}
		}
	}
	return "", nil
}

// Placed reports whether the version vid of the item folder itemDir is in
// the record: its folder holds its version.json, whether or not the catalog
// recorded it. It is an error while the storage of the folder is away.
func Placed(itemDir, vid string) (bool, error) {
	if itemDir == "" {
		return false, nil
	}
	return isThere(filepath.Join(VersionDir(itemDir, vid), VersionFile))
}

// ArrivalOf is where the original of the source s arrived: its place while it
// lies outside the library's record, else (in its version's folder) the
// arrivals joined with its library path, the place it had among them; ""
// when neither says. The files that came with it (its sidecars) lie there.
func (p Paths) ArrivalOf(s *Source) string {
	if s.ArrivalPath != nil && !p.InRecord(*s.ArrivalPath) {
		return filepath.Clean(*s.ArrivalPath)
	}
	if s.ArrivalPath != nil { // an original lies on one storage, wherever on it
		p = p.Holding(*s.ArrivalPath)
	}
	if s.LibraryPath != nil && *s.LibraryPath != "" && p.Arrivals != "" {
		path := filepath.Join(p.Arrivals, filepath.FromSlash(*s.LibraryPath))
		if Within(p.Arrivals, path) {
			return path
		}
	}
	return ""
}

// InRecord reports whether path lies in the library's record: under movies/,
// series/ or people/ of the storage it lies on.
func (p Paths) InRecord(path string) bool {
	for _, top := range p.Holding(path).RecordTops() {
		if Within(top, path) {
			return true
		}
	}
	return false
}

// IsTakenRefused reports whether err is Postgres refusing a version taken in:
// the check on a version's state that migration 044 widens.
func IsTakenRefused(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "23514" && pe.TableName == "com_nalet_katalog_itemversions"
}
