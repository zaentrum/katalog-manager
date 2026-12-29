package library

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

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
	at := folder(own)
	return storage.RefuseOther(d.Name, at, p.Config().NameOf(at)), nil
}

// AwayOf asks the storage of the title itemID for its mark, and refuses what
// would read or change its files while that is away (STORAGE_AWAY); nil where it
// is there, and where there is none to ask.
func (p Paths) AwayOf(ctx context.Context, q Querier, itemID string) (*storage.Refused, error) {
	own, err := p.OfTitle(ctx, q, itemID)
	if err != nil {
		return nil, err
	}
	refused := RefusedAway(storage.There(ctx, own.Root))
	if refused != nil && storage.Unknown(own.Root) { // this instance does not know it yet
		name, err := store.StorageName(ctx, q, own.storage)
		if err != nil {
			return nil, err
		}
		return storage.RefuseAway(name), nil
	}
	return refused, nil
}

// Moved reports whether the title pl lies on another storage by now (L.C27): what
// worked out its folder asks once it holds the title's lock. With one storage it
// asks nothing.
func (p Paths) Moved(ctx context.Context, q Querier, pl Place) (bool, error) {
	if !p.Set().Several() {
		return false, nil
	}
	now, err := store.StorageOf(ctx, q, pl.ID)
	return err == nil && now != pl.Storage, err
}

// KeptThere is the condition that the storage of the item i (a name of the items
// in the query around it) is there, each asked for its mark now: what works
// through titles leaves out those of a storage that is away, and they stay owed.
// With one storage it is no condition.
func (p Paths) KeptThere(ctx context.Context, i string) string {
	return p.keptWhere(i, func(q Paths) bool { return storage.There(ctx, q.Root) == nil })
}

func (p Paths) keptWhere(i string, is func(Paths) bool) string {
	if !p.Set().Several() {
		return "true"
	}
	those := []string{}
	for _, q := range p.Storages() {
		if is(q) {
			those = append(those, "'"+strings.ReplaceAll(q.storage, "'", "''")+"'")
		}
	}
	return `COALESCE(` + store.StorageIDSQL(i) + `, '') = ANY(ARRAY[` + strings.Join(those, ", ") + `]::text[])`
}

// TitleThere is KeptThere of the item whose id the expression id is.
func (p Paths) TitleThere(ctx context.Context, id string) string {
	return p.titleWhere(id, p.KeptThere(ctx, "kept"))
}

// TitleSteady is TitleThere of a storage that was not away lately either: only a
// read of an original there that never came back failed.
func (p Paths) TitleSteady(ctx context.Context, id string) string {
	since := time.Now().Add(-lately)
	return p.titleWhere(id, p.keptWhere("kept", func(q Paths) bool { return storage.WasAway(ctx, since, q.Root) == nil }))
}

func (p Paths) titleWhere(id, kept string) string {
	if !p.Set().Several() {
		return kept
	}
	return `COALESCE((SELECT ` + kept + ` FROM com_nalet_katalog_items kept WHERE kept.id = ` + id + `), true)`
}

// lately is how long after a storage was away a file on it that could not be
// read is not taken for one that can't be: whoever read it may have begun while
// it was away, and said so late.
const lately = time.Hour

// AwayLately reports whether the storage of the title itemID is away, or was
// lately: a read of its original that failed says nothing of the file then.
func (p Paths) AwayLately(ctx context.Context, q Querier, itemID string) (bool, error) {
	away, err := p.WasAway(ctx, q, itemID, time.Now().Add(-lately))
	return away != nil, err
}

// WasAway is why the storage of the title itemID is away, or was since; nil
// where it was there all along, and with one storage.
func (p Paths) WasAway(ctx context.Context, q Querier, itemID string, since time.Time) (*Away, error) {
	if !p.Set().Several() {
		return nil, nil
	}
	own, err := p.OfTitle(ctx, q, itemID)
	if err != nil {
		return nil, err
	}
	return storage.WasAway(ctx, since, own.Root), nil
}

// RefusedAway is the refusal of what met err, where that says that a storage is
// away; nil for any other error, and none.
func RefusedAway(err error) *storage.Refused {
	if away := StorageAway(err); away != nil {
		return storage.RefuseAway(away.Storage)
	}
	return nil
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

// LinksElsewhere reports whether the link at path leads to another storage than
// the one it lies on, also to one that is away.
func (p Paths) LinksElsewhere(path string) bool {
	if !p.Set().Several() {
		return false
	}
	target, err := storage.EvalSymlinks(path)
	if away := StorageAway(err); away != nil {
		own := p.Set().ByID(p.Holding(path).storage)
		return own == nil || away.Storage != own.Name
	}
	return err == nil && p.LeadsElsewhere(path, target)
}

// WaitsToReplace reports whether the file at path, in the arrivals, is one that
// was handed over to replace a title's file and lies in its storage's folder for
// those too: a replace gives it its name in the arrivals before the title has it,
// and one whose storage went away then leaves it both. It is no title of its own,
// and the replace takes it as it is once it is asked again. With one storage none
// is.
func (p Paths) WaitsToReplace(path string) (bool, error) {
	at := p.Holding(path)
	if !p.Set().Several() || filepath.Dir(path) != filepath.Clean(at.Arrivals) {
		return false, nil
	}
	fi, err := storage.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false, err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Nlink < 2 {
		return false, nil
	}
	is := false
	err = storage.WalkDir(at.ReplaceDir(), func(name string, e fs.DirEntry, err error) error {
		if NotThere(err) || err == nil && (e.IsDir() || e.Name() != filepath.Base(path)) {
			return nil
		}
		if err != nil {
			return err
		}
		if other, err := e.Info(); err == nil && os.SameFile(fi, other) {
			is = true
			return fs.SkipAll
		} else if err != nil && !NotThere(err) {
			return err
		}
		return nil
	})
	return is, err
}

// Replacing is why a scan passes over a file that waits to replace a title's
// (WaitsToReplace), and an ingest refuses one.
const Replacing = "This file waits to replace the file of a title."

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
	fi, err := storage.Stat(path)
	if NotThere(err) {
		return false, nil
	}
	return err == nil && fi.IsDir(), err
}
