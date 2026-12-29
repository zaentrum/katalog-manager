package moves

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Whether a title is whole in a folder. The name of a folder says nothing of what lies
// in it: a title is there where its record names it, and its files are what the catalog
// says of them.

// lacking is a file that is to be there and is not, or is another.
type lacking struct{ file, why string }

func (e *lacking) Error() string { return e.file + " " + e.why }

// lies is what lies at path, a file or a folder, and lacking where nothing does or it is
// neither: a link leads anywhere.
func lies(path string) (fs.FileInfo, error) {
	fi, err := storage.Lstat(path)
	switch {
	case library.NotThere(err):
		return nil, &lacking{path, "is not there"}
	case err != nil:
		return nil, err
	case !fi.IsDir() && !fi.Mode().IsRegular():
		return nil, &lacking{path, "is no file and no folder"}
	}
	return fi, nil
}

// names is nil where the record at path is one, and has id as key.
func names(path, key, id string) error {
	if fi, err := lies(path); err != nil {
		return err
	} else if fi.IsDir() {
		return &lacking{path, "is a folder"}
	}
	raw, err := storage.ReadFile(path)
	if err != nil {
		return err
	}
	doc, err := library.DecodeDoc(raw)
	if err != nil {
		return &lacking{path, "is no record: " + err.Error()}
	}
	if is, _ := doc.Get(key); is != id {
		return &lacking{path, fmt.Sprintf("is the record of %v", is)}
	}
	return nil
}

// isOriginal is nil where the file at path is the original s, by its size and its quick
// hash.
func isOriginal(path string, s *library.Source) error {
	if fi, err := lies(path); err != nil {
		return err
	} else if fi.IsDir() || fi.Size() != s.SizeBytes {
		return &lacking{path, "is not of the size on record"}
	}
	if s.QH1 == nil {
		return nil
	}
	if _, qh1, err := library.QH1(path); library.NotThere(err) {
		return &lacking{path, "is not there"}
	} else if err != nil {
		return err
	} else if qh1 != *s.QH1 {
		return &lacking{path, "is not the file on record"}
	}
	return nil
}

// isWhole is nil where the folder dir holds the version id with its package, each of its
// files there and of the size on record.
func isWhole(ctx context.Context, dir, id string) error {
	if err := names(filepath.Join(dir, library.VersionFile), "versionId", id); err != nil {
		return err
	}
	_, err := library.VerifyVersionContext(ctx, dir, false)
	return errors.Join(ctx.Err(), err)
}

// atHome is nil where the title id is whole on the storage home it is kept on, as q has
// it: its record is there, and all that the catalog has on record in its folder, with
// each whole version's chain, each original's quick hash and each attached subtitle's
// hash. files says that the catalog has a file of it at all.
//
// It is strict, as something is to go for it that may be all there is: what the catalog
// has and is not there, or can't be read, is an error. So is a storage that is away, or
// was meanwhile.
func (s *Service) atHome(ctx context.Context, q store.Querier, pl library.Place, home *storage.Disk) (files bool, err error) {
	began, dir := time.Now(), filepath.Join(s.files.On(home).Root, s.foldersOf(pl, nil)[0])
	defer func() {
		if away := storage.WasAway(ctx, began, dir); err != nil && away != nil { // it says nothing of the title
			err = away
		}
	}()
	if err := home.Ask(ctx); err != nil {
		return false, err
	}
	if err := names(filepath.Join(dir, library.ItemFile), "itemId", pl.ID); err != nil {
		return false, err
	}
	own, beside, err := store.RecordedPaths(ctx, q, pl.ID)
	if err != nil {
		return false, err
	}
	for i, path := range append(slices.Clone(own), beside...) {
		if !library.Within(dir, path) {
			if i < len(own) {
				return true, &lacking{path, "is no file of its folder"}
			}
			continue // it is another's, or lies where no move takes it
		}
		if _, err := lies(path); err != nil {
			return true, err
		}
		if sum, attached := library.AttachedSum(filepath.Base(path)); attached {
			if is, _, err := library.SHA256FileContext(ctx, path); err != nil {
				return true, err
			} else if is != sum {
				return true, &lacking{path, "is not the file its name says"}
			}
		}
	}
	versions, err := library.VersionsOf(ctx, q, pl.ID)
	if err != nil {
		return true, err
	}
	for _, v := range versions {
		if v.State != library.VersionComplete && v.State != library.VersionSuperseded {
			continue
		}
		if v.Dir == nil {
			return true, fmt.Errorf("version %s is whole and has no folder on record", v.ID)
		}
		if err := isWhole(ctx, *v.Dir, v.ID); err != nil {
			return true, err
		}
	}
	sources, err := library.SourcesOf(ctx, q, pl.ID)
	if err != nil {
		return true, err
	}
	for _, o := range sources {
		if o.ArrivalPath == nil || !slices.Contains([]string{library.SourcePresent, library.SourceSuperseded, library.SourceRetiring}, o.State) {
			continue
		}
		if err := isOriginal(*o.ArrivalPath, o); err != nil {
			return true, err
		}
	}
	return len(own) > 0, home.Ask(ctx)
}

// ofAVersion reports whether the file rel of a title's folder is one of a version, or of
// an extra: what no catalog can write anew.
func ofAVersion(rel string) bool {
	return strings.HasPrefix(rel, "versions/") || strings.HasPrefix(rel, "extras/")
}
