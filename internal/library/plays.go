package library

import (
	"context"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// Whoever hands a file over may delete it once it is told which title of the
// library is the one it handed over. So that is said only of a file no title
// plays (Unplayed), by whatever name: a title made by a scan can be the file's
// under another path, a link of it or a second name.

// playedWait is how long a refusal waits for who writes the catalog's files now,
// before it names no title.
const playedWait = 2 * time.Second

// playedAtMost is how many files a refusal looks at before it names no title.
const playedAtMost = 5000

// playedSQL reads the files that may be the one of the size @size at @path, by
// the table they are kept in: those at the path, those of the size or of one
// nobody noted, and those of @item whatever their size. A package's manifest is
// one at its own path alone.
var playedSQL = map[string]string{
	"com_nalet_katalog_playbackassets": `SELECT path FROM com_nalet_katalog_playbackassets WHERE path = @path
		OR path IS NOT NULL AND COALESCE(kind, 'primary') <> 'packaged' AND (sizebytes IS NULL OR sizebytes = @size OR item_id = @item)`,
	store.SourcesTable: `SELECT arrivalpath FROM ` + store.SourcesTable + ` WHERE arrivalpath IS NOT NULL
		AND state NOT IN ('deleted', 'removed') AND (arrivalpath = @path OR sizebytes = @size OR item_id = @item)`,
	"com_nalet_katalog_itemextras": `SELECT sourcepath FROM com_nalet_katalog_itemextras WHERE sourcepath IS NOT NULL AND removedat IS NULL
		AND (sourcepath = @path OR sourcesize IS NULL OR sourcesize = @size OR item_id = @item)`,
}

// Unplayed reports, "" for yes, whether it is certain that no title of the
// catalog plays the file at path, holds it as an original or as an extra, and
// that the item is there: why not otherwise, which what cannot be told is too.
// It looks at the files first, and then again while nobody writes the
// catalog's, at those that came since: a title that comes to play the file
// meanwhile is seen. q holds no lock of the catalog's then.
func Unplayed(ctx context.Context, q Beginner, path, item string) (why string, err error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "the file cannot be read: " + err.Error(), nil
	}
	key, err := keyOf(path, fi)
	if err != nil {
		return err.Error(), nil
	}
	l := &Look{Wait: playedWait}
	for table := range playedSQL {
		var there bool
		if err := q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&there); err != nil {
			return "", err
		}
		if there {
			l.tables = append(l.tables, table)
		}
	}
	slices.Sort(l.tables)
	seen := map[string]bool{}
	of := pgx.NamedArgs{"path": path, "size": fi.Size(), "item": item}
	look := func(q Querier) (string, error) {
		for _, table := range l.tables {
			rows, err := q.Query(ctx, playedSQL[table], of)
			if err != nil {
				return "", err
			}
			paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				return "", err
			}
			for _, p := range paths {
				if seen[p] {
					continue
				}
				if seen[p] = true; len(seen) > playedAtMost {
					return "too many files of the library may be it", nil
				}
				if why := playedAt(p, path, key); why != "" {
					return why, nil
				}
			}
		}
		return "", nil
	}
	if why, err := look(q); err != nil || why != "" {
		return why, err
	}
	err = pgx.BeginFunc(ctx, q, func(tx pgx.Tx) error {
		if err := l.lock(ctx, tx); err != nil {
			return err
		}
		var there bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_items WHERE id = $1)`, item).Scan(&there); err != nil {
			return err
		}
		if !there {
			why = "item " + item + " was removed meanwhile"
			return nil
		}
		var err error
		why, err = look(tx)
		return err
	})
	if LockTaken(err) {
		return "the files of the library are being changed", nil
	}
	return why, err
}

// playedAt says why the catalog's file at p may be the one at path, whose key is
// key; "" when it is another, or nothing is there.
func playedAt(p, path string, key fileKey) string {
	if p == path {
		return "the library has it at this path"
	}
	fi, err := os.Stat(p)
	if NotThere(err) {
		return ""
	}
	var is bool
	var k fileKey
	if err == nil {
		k, err = keyOf(p, fi)
	}
	if err == nil {
		is, err = key.same(k)
	}
	switch {
	case err != nil:
		return fmt.Sprintf("whether it is %s cannot be told: %v", p, err)
	case is:
		return "a title of the library has this very file, at " + p
	}
	return ""
}
