package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The codes of a change of a library, or of where titles are, that is not any
// more what the caller was shown of it (Seen).
const (
	RefusedLibraryChanged = "LIBRARY_CHANGED"
	RefusedTitlesChanged  = "TITLES_CHANGED"
)

// Seen is what a caller was shown before it asked for a change: the change is
// made only while that holds, and else refused with LIBRARY_CHANGED or
// TITLES_CHANGED. What is nil is not compared.
type Seen struct {
	// Fingerprint is the library's own (Library.Fingerprint); ToFingerprint
	// that of the library a deleted one's titles move to.
	Fingerprint, ToFingerprint *string
	// Titles is how many movies or series a library to delete held.
	Titles *int32
	// Places is in which library each title to move was (Store.TitlePlaces).
	Places *string
}

// fingerprint names a value that has a form in JSON.
func fingerprint(v any) string {
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}

// Fingerprint names what an admin set of the library: its name, its kind, when
// it is scanned and its folders. It is another once one of them changes, and
// the same while titles come and go and scans run.
func (l *Library) Fingerprint() string {
	type folder struct {
		ID           string
		Volume, Path *string
		Default      bool
	}
	folders := make([]folder, 0, len(l.Folders))
	for _, f := range l.Folders {
		folders = append(folders, folder{f.ID, f.Volume, f.Path, f.Default})
	}
	slices.SortFunc(folders, func(a, b folder) int { return strings.Compare(a.ID, b.ID) })
	return fingerprint([]any{l.ID, l.Name, l.Kind, l.ScanMode, l.ScanInterval, folders})
}

// TitlePlaces names in which library each of the items ids is: it is another
// once one of them is in another library, or is gone.
func (s *Store) TitlePlaces(ctx context.Context, ids []string) (string, error) {
	in := map[string]string{}
	if ok, err := librariesReady(ctx, s.pool); err != nil || !ok {
		return fingerprint(in), err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, COALESCE(library_id, '') FROM com_nalet_katalog_items WHERE id = ANY($1)`, ids)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var id, library string
		if err := rows.Scan(&id, &library); err != nil {
			return "", err
		}
		in[id] = library
	}
	return fingerprint(in), rows.Err()
}

// changed refuses a change of the library l, as the transaction that makes it
// reads it, where it is not the one of the fingerprint seen.
func (l *Library) changed(seen *string) error {
	if seen != nil && *seen != l.Fingerprint() {
		return refused(RefusedLibraryChanged)
	}
	return nil
}

// asSeen refuses a change of the library id, as tx reads it, where it has not the
// fingerprint, or not so many titles, as was seen. What is nil is not compared.
func asSeen(ctx context.Context, tx pgx.Tx, id string, fingerprint *string, titles *int32) error {
	if fingerprint == nil && titles == nil {
		return nil
	}
	l, err := theLibrary(ctx, tx, id)
	if err != nil {
		return err
	}
	if titles != nil && *titles != l.Titles {
		return refused(RefusedLibraryChanged)
	}
	return l.changed(fingerprint)
}

// whatWasSeen is what a caller gave of it, at most once.
func whatWasSeen(seen []Seen) Seen {
	if len(seen) == 0 {
		return Seen{}
	}
	return seen[0]
}

// notEmpty refuses to delete l for what it holds.
func (l *Library) notEmpty() error {
	return &LibraryRefused{Code: RefusedLibraryNotEmpty, Loose: l.Titles == 0}
}

// WhyNotDeleted is what DeleteLibrary would refuse l with, given moveTo; to is
// the library of that id, nil when there is none.
func (l *Library) WhyNotDeleted(moveTo *string, to *Library) error {
	switch {
	case (moveTo == nil || *moveTo == l.ID) && l.Holds:
		return l.notEmpty()
	case moveTo == nil:
		return nil
	case *moveTo == l.ID:
		return refused(RefusedLibraryItself)
	case to == nil:
		return &LibraryRefused{Code: RefusedNotFound, What: "unknown library: " + *moveTo}
	case to.Kind != l.Kind:
		return refused(RefusedLibraryKind)
	}
	return nil
}
