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

// RefusedLibraryChanged is the code of a change of a library that is not any
// more what the caller was shown of it (Seen).
const RefusedLibraryChanged = "LIBRARY_CHANGED"

// Seen is what a caller was shown of a library before it asked for a change of
// it: the change is made only while that holds, and else refused with
// LIBRARY_CHANGED. What is nil is not compared.
type Seen struct {
	// Fingerprint is the library's own (Library.Fingerprint); ToFingerprint
	// that of the library a deleted one's titles move to.
	Fingerprint, ToFingerprint *string
	// Titles is how many movies or series a library to delete held.
	Titles *int32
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
	// Strings, numbers and booleans always have a form in JSON.
	b, _ := json.Marshal([]any{l.ID, l.Name, l.Kind, l.ScanMode, l.ScanInterval, folders})
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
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
