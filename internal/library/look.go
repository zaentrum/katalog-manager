package library

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/storage"
)

// What a deletion asks of the catalog's files (Look): the rows read once and
// then those written since, and what of them holds a file.

// read reads the rows of the catalog's files, as q sees them: all of them the
// first time, then those written since. One whose transaction had not ended when
// it read last is among those: the oldest one still open then is where it goes
// on from. The age of a row's transaction tells it whatever number it has, and
// one of which it does not is read again.
func (l *Look) read(ctx context.Context, q Querier) error {
	if l.tables == nil {
		var tables []string
		reads := map[string]string{}
		for _, t := range holderTables {
			var there bool
			if err := q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL`, t.name).Scan(&there); err != nil {
				return err
			}
			if there {
				tables, reads[t.kind] = append(tables, t.name), t.sql
			} else if t.kind == HolderAsset {
				return fmt.Errorf("the catalog has no table %s", t.name)
			}
		}
		l.tables, l.reads = tables, reads
	}
	// asked before the rows are read, so that none is missed between
	var oldest string
	if err := q.QueryRow(ctx, `SELECT (txid_snapshot_xmin(txid_current_snapshot()) % 4294967296)::text`).Scan(&oldest); err != nil {
		return err
	}
	since, args := "", []any{}
	if l.since != "" {
		since, args = ` AND age(xmin) <= age($1::text::xid)`, append(args, l.since)
	}
	var each []string
	for _, t := range holderTables {
		if sql := l.reads[t.kind]; sql != "" {
			each = append(each, sql+since)
		}
	}
	rows, err := l.holders(ctx, q, strings.Join(each, " UNION ALL "), args...)
	if err != nil {
		return err
	}
	for _, h := range rows {
		l.take(h)
	}
	if l.since == "" {
		l.begun = time.Now()
	}
	l.since = oldest
	return nil
}

func (l *Look) holders(ctx context.Context, q Querier, sql string, args ...any) ([]Holder, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (h Holder, err error) {
		err = row.Scan(&h.Path, &h.Item, &h.ID, &h.Kind, &h.packaged)
		h.ours = l.ours(h.Path)
		return h, err
	})
}

// take takes the row h in: where its path leads is looked at next, unless it was
// and something lay there.
func (l *Look) take(h Holder) {
	key, path := h.key(), withoutEnd(h.Path)
	old, had := l.rows[key]
	if was := withoutEnd(old.Path); had && was != path {
		l.at[was] = slices.DeleteFunc(l.at[was], func(k string) bool { return k == key })
		had = false
	}
	if !had {
		l.at[path] = append(l.at[path], key)
	}
	l.rows[key] = h
	if _, seen := l.ways[path]; !seen || l.open[path] {
		l.ahead[path] = true
	}
}

// standing are those of the rows known that q still finds with their paths, and
// that may hold g.
func (l *Look) standing(ctx context.Context, q Querier, g Going, known []Holder) ([]Holder, error) {
	ids := map[string][]string{}
	for _, h := range known {
		ids[h.Kind] = append(ids[h.Kind], h.ID)
	}
	var out []Holder
	for kind, ids := range ids {
		now, err := l.holders(ctx, q, l.reads[kind]+` AND id = ANY($1)`, ids)
		if err != nil {
			return nil, err
		}
		for _, h := range now {
			if withoutEnd(h.Path) == withoutEnd(l.rows[h.key()].Path) && l.counts(h, g) {
				out = append(out, h)
			}
		}
	}
	slices.SortFunc(out, byKind)
	return out, nil
}

// ofPath are the rows of path that may hold g.
func (l *Look) ofPath(path string, g Going) (out []Holder) {
	for _, key := range l.at[withoutEnd(path)] {
		if h := l.rows[key]; l.counts(h, g) {
			out = append(out, h)
		}
	}
	return out
}

// Going is a file that is to go.
type Going struct {
	// Path is where the catalog says it is, and Real where that is with the
	// links of its folders followed, which is what is deleted.
	Path, Real string
	// Own tells the rows that keep nothing: those whose file it is, which go or
	// change with it. nil for none.
	Own func(Holder) bool
	// First is given the transaction the file goes in as soon as it is begun,
	// for a lock that comes before those of the catalog's files, or to ask in
	// it later: its error keeps the file. nil for none.
	First func(ctx context.Context, tx pgx.Tx) error
	// Still is asked right before the file goes whether what it goes for is
	// there still, the title's new file or its package: its error keeps the
	// file. nil for none.
	Still func() error
}

// Hold is why a file stays, "" when nothing keeps it: By is the row whose file
// it is, Untold the first of which that cannot be told, and Unread the catalog's
// error when it could not be asked.
type Hold struct {
	Why    string
	By     *Holder
	Untold *Untold
	Unread error
}

func unread(err error) Hold {
	return Hold{Why: "whether the catalog holds it still could not be read: " + err.Error(), Unread: err}
}

// ours reports whether the platform's own processes wrote the file at path: in
// the record or the package store.
func (l *Look) ours(path string) bool {
	return l.p.InRecord(path) || l.cfg.PackagesRoot != "" && Within(l.cfg.PackagesRoot, path)
}

// counts reports whether h may hold g: not a row of its own, nor one of a file on
// another storage, nor a manifest or, unless g is one too, a subtitle the packager
// wrote, which leads to no other file.
func (l *Look) counts(h Holder, g Going) bool {
	switch {
	case g.Own != nil && g.Own(h):
		return false
	case l.p.Set().Several() && l.p.Holding(h.Path).storage != l.p.Holding(g.Path).storage:
		return false
	case withoutEnd(h.Path) == withoutEnd(g.Path):
		return true
	case h.packaged:
		return false
	}
	return h.Kind != HolderSubtitle || !h.ours || l.ours(g.Path)
}

// Ask says of each of files what of the catalog, as q reads it, holds it now,
// or what of it cannot be told; nothing of one that is not there. A deletion
// that follows looks at what the catalog got since alone.
func (l *Look) Ask(ctx context.Context, q Querier, files ...Going) []Hold {
	out := make([]Hold, len(files))
	err := l.read(ctx, q)
	for i, g := range files {
		if err != nil {
			out[i] = unread(err)
			continue
		}
		fi, err := storage.Lstat(g.Real)
		if NotThere(err) {
			continue
		}
		var key fileKey
		if err == nil {
			key, err = keyOf(g.Real, fi)
		}
		if err != nil {
			out[i] = Hold{Why: err.Error()}
			continue
		}
		out[i] = l.ask(ctx, q, g, name{g.Real, key})
	}
	return out
}

// ask is Ask of one file, the rows read (read).
func (l *Look) ask(ctx context.Context, q Querier, g Going, n name) Hold {
	named, err := l.standing(ctx, q, g, l.ofPath(g.Path, g))
	if err != nil {
		return unread(err)
	}
	if len(named) > 0 {
		why := "it is " + named[0].String()
		if named[0].Kind == HolderAsset {
			why += " still"
		}
		return Hold{Why: why, By: &named[0]}
	}
	away, err := l.catchUp(ctx, q, g.Path)
	if err != nil {
		return Hold{Why: err.Error(), Unread: err}
	}
	held, unsure := l.leading(g, n, l.files[n.key.ino], away)
	if held, err = l.standing(ctx, q, g, held); err != nil {
		return unread(err)
	}
	if len(held) > 0 {
		return Hold{Why: tooBy(held[0], held[0].Path), By: &held[0]}
	}
	hold := l.untold(ctx, q, g, n, append(unsure, l.leadingNowhere(g, n, away)...), away, nil)
	if hold.By == nil && hold.Unread == nil && !l.lies(g.Path, away.folders) {
		return Hold{Why: "its folder was taken out of its library meanwhile"}
	}
	return hold
}

// leadingNowhere are the rows whose paths lead to nothing or cannot be followed,
// of which it cannot be told whether they come by the name n: any file's, but
// for those that come by it on their way.
func (l *Look) leadingNowhere(g Going, n name, away outOfReach) []Holder {
	_, open := l.leading(g, n, slices.DeleteFunc(slices.Collect(maps.Keys(l.open)), func(path string) bool {
		return slices.Contains(l.files[n.key.ino], path)
	}), away)
	return open
}

// Untold is a row of the catalog of which it cannot be told whether the file it
// names is one that goes, and Why.
type Untold struct {
	Holder
	Why error
}

// Untold are the rows that keep the file g as Ask said last, each path of a title
// once: those of the first atATime there are, and all says whether there are no
// others.
func (l *Look) Untold(ctx context.Context, q Querier, g Going) (rows []Untold, all bool, err error) {
	fi, err := storage.Lstat(g.Real)
	if err != nil {
		return nil, false, err
	}
	key, err := keyOf(g.Real, fi)
	if err != nil {
		return nil, false, err
	}
	away, err := l.catchUp(ctx, q, g.Path)
	if err != nil {
		return nil, false, err
	}
	n := name{g.Real, key}
	_, unsure := l.leading(g, n, l.files[key.ino], away)
	unsure = append(unsure, l.leadingNowhere(g, n, away)...)
	slices.SortFunc(unsure, byKind)
	seen := map[[2]string]bool{}
	hold := l.untold(ctx, q, g, n, unsure[:min(atATime, len(unsure))], away, func(u Untold) {
		if at := [2]string{u.Item, withoutEnd(u.Path)}; !seen[at] {
			seen[at] = true
			rows = append(rows, u)
		}
	})
	return rows, len(unsure) <= atATime, hold.Unread
}

func tooBy(h Holder, path string) string {
	why := "it is " + h.String()
	if h.Kind == HolderAsset {
		why += " too"
	}
	return why + ", by " + path
}

// catchUp follows the paths that are to be followed on the storage of the file at
// of, and says what is away there now.
func (l *Look) catchUp(ctx context.Context, q Querier, of string) (outOfReach, error) {
	if l.Looking != nil {
		l.Looking("to look")
	}
	l.on = l.p.Holding(of).storage
	paths := slices.DeleteFunc(slices.Collect(maps.Keys(l.ahead)), l.apart)
	l.follow(paths)
	if l.Looking != nil {
		l.Looking("looked")
	}
	// What is away is asked after the files, so that a disk that went away
	// while they were looked at is away; those not found are looked at once more
	// after it, so that one that was back by then is seen.
	away, err := l.away(ctx, q)
	if err != nil {
		return away, err // they are followed again the next time
	}
	maps.DeleteFunc(l.ahead, func(path string, _ bool) bool { return !l.apart(path) })
	l.follow(slices.DeleteFunc(paths, func(path string) bool { return l.ways[path].gone == "" || l.ways[path].err != nil }))
	return away, nil
}

// leading are the rows of paths that come by the name n, and those of which that
// cannot be told.
func (l *Look) leading(g Going, n name, paths []string, away outOfReach) (held, unsure []Holder) {
	for _, path := range paths {
		rows := l.ofPath(path, g)
		if len(rows) == 0 {
			continue
		}
		if is, err := l.leads(path, n, away); is {
			held = append(held, rows...)
		} else if err != nil {
			unsure = append(unsure, rows...)
		}
	}
	return held, unsure
}

// leads reports whether path comes by the name n; an error says why that cannot
// be told.
func (l *Look) leads(path string, n name, away outOfReach) (bool, error) {
	w := l.ways[path]
	is, err := w.leadsBy(n)
	if is || w.gone == "" {
		return is, err
	}
	return false, l.whyAway(path, w, err, away)
}

// whyAway says why the file at path, whose way w ends where nothing is, may be
// out of reach and not gone, nil when it is gone: err is what following it said.
func (l *Look) whyAway(path string, w way, err error, away outOfReach) error {
	if err == nil && !slices.ContainsFunc(l.known, func(dir string) bool { return Within(dir, path) }) {
		err = &Away{Why: "it is not there, and it lies in no folder the catalog looks in: its disk may not be mounted", Fix: fixGone}
	}
	if by := away.of(path, w.gone); by != nil {
		err = by
	}
	return err
}

// atATime is how many of the rows of which nothing can be told are read again at
// a time: one that stands is enough.
const atATime = 200

// untold says of which of rows, of those that stand, it cannot be told whether
// they hold g, nothing when there is none. An original that is not where it
// arrived is looked for where the packager has it, whose moving it may leave the
// folder it arrived in as empty as a disk that is not mounted does. With each it
// is given all of them, and goes on.
func (l *Look) untold(ctx context.Context, q Querier, g Going, n name, rows []Holder, away outOfReach, each func(Untold)) Hold {
	slices.SortFunc(rows, byKind)
	for some := range slices.Chunk(rows, atATime) {
		standing, err := l.standing(ctx, q, g, some)
		if err != nil {
			return unread(err)
		}
		for _, h := range standing {
			_, why := l.leads(withoutEnd(h.Path), n, away)
			at, err := l.movedTo(ctx, q, h)
			var disk *fs.PathError
			switch {
			case errors.As(err, &disk):
				why = err
			case err != nil:
				return unread(err)
			case at != "":
				is, err := wayOf(at, l.leftEmpty).leadsBy(n)
				if is {
					return Hold{Why: tooBy(h, at), By: &h}
				}
				if err == nil {
					continue
				}
				why = err
			}
			if each != nil {
				each(Untold{h, why})
				continue
			}
			return Hold{Why: fmt.Sprintf("whether it is the file of item %s at %s cannot be told: %v", h.Item, h.Path, why), Untold: &Untold{h, why}}
		}
	}
	return Hold{}
}

// movedTo is where the packager has the original the row h names, which is not
// where it arrived: in the folder it builds its version in (StagedOriginal), or
// in the version's own, not handed over yet (UnrecordedOriginal). "" when it is
// in neither, or nothing says that the file there is it.
func (l *Look) movedTo(ctx context.Context, q Querier, h Holder) (string, error) {
	if h.Kind != HolderOriginal && h.Kind != HolderAsset || l.reads[HolderOriginal] == "" || l.ways[withoutEnd(h.Path)].gone == "" {
		return "", nil
	}
	sources, err := SourcesOf(ctx, q, h.Item)
	if err != nil {
		return "", err
	}
	for _, s := range sources {
		if s.ArrivalPath == nil || withoutEnd(*s.ArrivalPath) != withoutEnd(h.Path) {
			continue
		}
		if at, err := l.p.StagedOriginal(ctx, q, s, *s.ArrivalPath); err != nil || at != "" {
			return at, err
		}
		pl, err := PlaceOf(ctx, q, h.Item)
		var none *Unplaced
		if errors.Is(err, ErrNoItem) || errors.As(err, &none) {
			continue
		}
		if err != nil {
			return "", err
		}
		if at, err := UnrecordedOriginal(ctx, q, l.p.ItemDir(pl), s); err != nil || at != "" {
			return at, err
		}
	}
	return "", nil
}

// In says which file in the folder dir something of the catalog holds, by
// whatever path, and what: of a folder that goes with all that is in it. "" when
// nothing does. A row whose path leads nowhere keeps no folder. dir is named as
// a file that goes is: where the catalog says that it is, and where that is.
func (l *Look) In(ctx context.Context, q Querier, dir Going) (file string, hold Hold) {
	if err := l.read(ctx, q); err != nil {
		return dir.Path, unread(err)
	}
	away, err := l.catchUp(ctx, q, dir.Path)
	if err != nil {
		return dir.Path, Hold{Why: err.Error(), Unread: err}
	}
	// what cannot be read cannot be deleted either, unless its storage comes back
	_ = storage.WalkDir(dir.Real, func(path string, d fs.DirEntry, err error) error {
		if gone := StorageAway(err); gone != nil {
			file, hold = dir.Path, Hold{Why: gone.Error()}
			return filepath.SkipAll
		}
		if err != nil || d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if gone := StorageAway(err); gone != nil {
			file, hold = dir.Path, Hold{Why: gone.Error()}
			return filepath.SkipAll
		}
		if err != nil {
			return nil
		}
		key, err := keyOf(path, fi)
		if err != nil || len(l.files[key.ino]) == 0 {
			return nil
		}
		g := Going{Path: dir.Path + strings.TrimPrefix(path, dir.Real), Real: path, Own: dir.Own}
		held, unsure := l.leading(g, name{path, key}, l.files[key.ino], away)
		by, err := l.standing(ctx, q, g, append(held, unsure...))
		switch {
		case err != nil:
			file, hold = g.Path, unread(err)
		case len(by) > 0:
			file, hold = g.Path, Hold{Why: tooBy(by[0], by[0].Path), By: &by[0]}
		default:
			return nil
		}
		return filepath.SkipAll
	})
	return file, hold
}
