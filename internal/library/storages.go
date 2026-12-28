package library

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The storage a title is kept on, and what making a volume a storage asks of the
// library (internal/storageops).

// KeptWith notes in q that the items ids, made of the file at path, are kept on
// its storage.
func (p Paths) KeptWith(ctx context.Context, q Querier, path string, ids ...string) error {
	return store.OnStorage(ctx, q, p.Holding(path).storage, ids...)
}

// Elsewhere refuses a file at path for a title of another storage
// (STORAGE_OTHER), whose folder it has to be in is what folder says of the
// title's paths; nil where it lies on the title's own.
func (p Paths) Elsewhere(ctx context.Context, q Querier, itemID, path string, folder func(Paths) string) (*storage.Refused, error) {
	if !p.Set().Several() {
		return nil, nil
	}
	own, err := p.OfTitle(ctx, q, itemID)
	if err != nil || own.storage == p.Holding(path).storage {
		return nil, err
	}
	d := p.Set().ByID(own.storage)
	if d == nil { // this instance does not know it yet
		name, err := store.StorageName(ctx, q, own.storage)
		if err != nil {
			return nil, err
		}
		return storage.RefuseAway(name), nil
	}
	return storage.RefuseOther(d.Name, folder(own)), nil
}

// LeadsElsewhere reports whether the file at path is, with its links followed
// to target, on another storage than the one its name is on.
func (p Paths) LeadsElsewhere(path, target string) bool {
	if !p.Set().Several() {
		return false
	}
	on := p.Holding(path).storage
	for _, q := range p.Storages() {
		if q.storage != on && Within(resolved(q.Root), target) {
			return true
		}
	}
	return false
}

// OtherStorage is why a scan passes over a link that leads to another storage,
// and an ingest refuses one.
const OtherStorage = "The link leads to another storage."

// ErrOtherStorage is a file on another storage than the title it would be of:
// no title moves with its original from one to another.
var ErrOtherStorage = errors.New("the file lies on another storage than its title")

// KnowsFilesIn reports whether the catalog knows a file in the folder root: of a
// title, an extra, a subtitle or a version.
func KnowsFilesIn(ctx context.Context, q Querier, root string) (bool, error) {
	var each []string
	for _, t := range holderTables {
		var there bool
		if err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, t.name).Scan(&there); err != nil {
			return false, err
		}
		if there {
			each = append(each, t.sql)
		}
	}
	if len(each) == 0 {
		return false, nil
	}
	var some bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM (`+strings.Join(each, " UNION ALL ")+`) f(path)
		WHERE starts_with(f.path, $1))`, strings.TrimSuffix(root, "/")+"/").Scan(&some)
	return some, err
}

// RecordedTitles are at most n movies and series of the first storage whose
// folder the library has: a version of theirs, or of an episode, is complete.
func RecordedTitles(ctx context.Context, q Querier, n int) ([]Place, error) {
	var there bool
	if err := q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_itemversions') IS NOT NULL`).Scan(&there); err != nil || !there {
		return nil, err
	}
	rows, err := q.Query(ctx, `SELECT DISTINCT v.item_id FROM com_nalet_katalog_itemversions v
		JOIN com_nalet_katalog_items i ON i.id = v.item_id
		WHERE v.dir IS NOT NULL AND v.state = 'complete' ORDER BY v.item_id LIMIT $1`, n)
	if err != nil {
		return nil, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	var out []Place
	for _, id := range ids {
		pl, err := PlaceOf(ctx, q, id)
		if notPlaced(err) || err == nil && pl.Storage != "" {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pl)
	}
	return out, nil
}

// IsFolder reports whether a folder is at path; nothing there is false.
func IsFolder(path string) (bool, error) {
	fi, err := os.Stat(path)
	if NotThere(err) {
		return false, nil
	}
	return err == nil && fi.IsDir(), err
}
