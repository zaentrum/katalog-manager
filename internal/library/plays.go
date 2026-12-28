package library

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Whoever hands a file over may delete it once it is told which title of the
// library is the one it handed over. So that is said only of a file no title
// plays (Unplayed), by whatever name: a title made by a scan can be the file's
// under another path, a link of it or a second name.

const (
	// playedWait is how long a refusal waits for who writes the catalog's files
	// now, before it names no title.
	playedWait = 2 * time.Second
	// playedAnswer is how long it waits for the disks each time it looks at
	// files: one that is mounted and does not answer lets go of nobody.
	playedAnswer = 2 * time.Second
	// playedAtMost is how many files it looks at before it names no title.
	playedAtMost = 5000
)

// playedNoSize is the size a file is kept with below which nothing is told by
// it: none was given, or a scan noted a symbolic link's own, which is that of
// the path it holds.
const playedNoSize = `4096`

// playedOwn are the item @item and the episode whose file covers it.
const playedOwn = `(SELECT id FROM com_nalet_katalog_items WHERE id = @item
	UNION ALL SELECT to_jsonb(i)->>'coveredby' FROM com_nalet_katalog_items i WHERE i.id = @item)`

// playedSQL reads the files that may be the one of the size @size at @path, by
// the table they are kept in: those at the path, those of the size or of one
// nobody noted, and those of @item and of the episode that covers it whatever
// their size. A package's manifest is one at its own path alone.
var playedSQL = map[string]string{
	"com_nalet_katalog_playbackassets": `SELECT path FROM com_nalet_katalog_playbackassets WHERE path = @path
		OR path IS NOT NULL AND COALESCE(kind, 'primary') <> 'packaged'
		AND (sizebytes IS NULL OR sizebytes < ` + playedNoSize + ` OR sizebytes = @size OR item_id IN ` + playedOwn + `)`,
	store.SourcesTable: `SELECT arrivalpath FROM ` + store.SourcesTable + ` WHERE arrivalpath IS NOT NULL
		AND state NOT IN ('deleted', 'removed')
		AND (arrivalpath = @path OR sizebytes < ` + playedNoSize + ` OR sizebytes = @size OR item_id IN ` + playedOwn + `)`,
	"com_nalet_katalog_itemextras": `SELECT sourcepath FROM com_nalet_katalog_itemextras WHERE sourcepath IS NOT NULL AND removedat IS NULL
		AND (sourcepath = @path OR sourcesize IS NULL OR sourcesize < ` + playedNoSize + ` OR sourcesize = @size OR item_id IN ` + playedOwn + `)`,
}

// playedStat is os.Stat of a file of the catalog; the tests have disks that do
// not answer.
var playedStat = storage.Stat

// played is the file a refusal is about, and what was looked at for it.
type played struct {
	path string
	key  fileKey
	look *Look
	away outOfReach
	seen map[string]bool
	stat func(string) (os.FileInfo, error)
}

// Unplayed reports, "" for yes, whether it is certain that no title of the
// catalog of cfg plays the file at path, holds it as an original or as an extra,
// and that the item has a file of its own that can be read, or is covered by one:
// why not otherwise, which what cannot be told is too. It looks at the files
// first, and then again while nobody writes the catalog's, at those that came
// since: a title written before that ends is seen. q is the pool, or holds no
// lock of the catalog's.
func Unplayed(ctx context.Context, q Beginner, cfg config.Config, path, item string) (why string, err error) {
	fi, err := storage.Stat(path)
	if err != nil {
		return "the file cannot be read: " + err.Error(), nil
	}
	if !fi.Mode().IsRegular() {
		return "it is no file, and what is in it may be a title's", nil
	}
	p := &played{path: path, seen: map[string]bool{}, stat: playedStat}
	if p.key, err = keyOf(path, fi); err != nil {
		return err.Error(), nil
	}
	// The roots and the folders of the libraries, and which of them are away.
	var unread error
	var ofPackages bool
	if !inTime(func() {
		if p.look, unread = LookOf(ctx, q, cfg); unread == nil {
			p.look.on = p.look.p.Holding(path).storage
			p.away, unread = p.look.away(ctx, q)
		}
		ofPackages = cfg.PackagesRoot != "" &&
			(Within(cfg.PackagesRoot, path) || Within(resolved(cfg.PackagesRoot), resolved(path)))
	}) {
		return noAnswer, nil
	}
	if unread != nil {
		return "", unread
	}
	if ofPackages {
		return "it lies where the packages are, and may be a part of one", nil
	}
	p.look.Wait = playedWait
	for table := range playedSQL {
		var there bool
		if err := q.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&there); err != nil {
			return "", err
		}
		if there {
			p.look.tables = append(p.look.tables, table)
		}
	}
	slices.Sort(p.look.tables)
	if why, err := p.by(ctx, q, item); err != nil || why != "" {
		return why, err
	}
	err = pgx.BeginFunc(ctx, q, func(tx pgx.Tx) (err error) {
		if err := p.look.lock(ctx, tx); err != nil {
			return err
		}
		if why, err = p.by(ctx, tx, item); err == nil && why == "" {
			why, err = fileless(ctx, tx, item)
		}
		return err
	})
	if LockTaken(err) {
		return "the files of the library are being changed", nil
	}
	return why, err
}

// noAnswer is why nothing is told while a disk does not answer.
const noAnswer = "the library's disks do not answer in time"

// inTime does do, and reports whether it was done within playedAnswer. What it
// writes may be read then only: otherwise it goes on by itself.
func inTime(do func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		do()
	}()
	select {
	case <-done:
		return true
	case <-time.After(playedAnswer):
		return false
	}
}

// saysOf asks each of paths, several at a time, and answers the first of their
// answers that says something, noAnswer when they take too long.
func saysOf(paths []string, ask func(i int, path string) string) string {
	says := make([]string, len(paths))
	if !inTime(func() {
		var all sync.WaitGroup
		for part := range min(looksAtOnce, len(paths)) {
			all.Add(1)
			go func() {
				defer all.Done()
				for i := part; i < len(paths); i += looksAtOnce {
					says[i] = ask(i, paths[i])
				}
			}()
		}
		all.Wait()
	}) {
		return noAnswer
	}
	return cmp.Or(says...)
}

// by says why a file the catalog has, as q reads it, may be the one handed over,
// of those not looked at yet; "" when none is.
func (p *played) by(ctx context.Context, q Querier, item string) (string, error) {
	var paths []string
	for _, table := range p.look.tables {
		rows, err := q.Query(ctx, playedSQL[table], pgx.NamedArgs{"path": p.path, "size": p.key.size, "item": item})
		if err != nil {
			return "", err
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", err
		}
		for _, path := range found {
			if path == p.path {
				return "the library has it at this path", nil
			}
			if !p.seen[path] && !p.look.apart(path) {
				p.seen[path] = true
				paths = append(paths, path)
			}
		}
	}
	if len(p.seen) > playedAtMost {
		return "too many files of the library may be it", nil
	}
	gone := make([]bool, len(paths))
	if why := saysOf(paths, func(i int, path string) (why string) {
		why, gone[i] = p.at(path)
		return why
	}); why != "" {
		return why, nil
	}
	var none []string
	for i, path := range paths {
		if gone[i] {
			none = append(none, path)
		}
	}
	if len(none) == 0 {
		return "", nil
	}
	// What is away is asked after the files, and those not found are looked at
	// once more after it (Look.catchUp).
	if !inTime(func() { p.away.dirs = p.look.awayDirs() }) {
		return noAnswer, nil
	}
	return saysOf(none, func(_ int, path string) string { return p.notAt(path) }), nil
}

func untold(path string, err error) string {
	return fmt.Sprintf("whether it is %s cannot be told: %v", path, err)
}

// at says why the catalog's file at path may be the one handed over, "" when it
// is another; gone reports that nothing is there.
func (p *played) at(path string) (why string, gone bool) {
	fi, err := p.stat(path)
	if NotThere(err) {
		return "", true
	}
	var is bool
	var k fileKey
	if err == nil {
		k, err = keyOf(path, fi)
	}
	if err == nil {
		is, err = p.key.same(k)
	}
	switch {
	case err != nil:
		return untold(path, err), false
	case is:
		return "a title of the library has this very file, at " + path, false
	}
	return "", false
}

// notAt says why the catalog's file at path, which was not there, may be the one
// handed over: it came back, or its disk may be away.
func (p *played) notAt(path string) string {
	w := wayOf(path, p.look.leftEmpty)
	if w.gone == "" && w.err == nil {
		why, gone := p.at(path)
		if gone {
			why = untold(path, os.ErrNotExist)
		}
		return why
	}
	if err := p.look.whyAway(path, w, w.err, p.away); err != nil {
		return untold(path, err)
	}
	return ""
}

// fileless says, as q reads it, why the item has no file that can be read, nor
// the episode that covers it; "" when one is. The file handed over may be the
// only one there is of it then.
func fileless(ctx context.Context, q Querier, item string) (string, error) {
	of := pgx.NamedArgs{"item": item}
	var there bool
	if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_items WHERE id = @item)`, of).Scan(&there); err != nil {
		return "", err
	}
	if !there {
		return "item " + item + " was removed meanwhile", nil
	}
	rows, err := q.Query(ctx, `SELECT path FROM com_nalet_katalog_playbackassets WHERE path IS NOT NULL
		AND COALESCE(kind, 'primary') <> 'trailer' AND item_id IN `+playedOwn, of)
	if err != nil {
		return "", err
	}
	paths, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", err
	}
	const reads = "reads"
	switch saysOf(paths, func(_ int, path string) string {
		if readable(path) {
			return reads
		}
		return ""
	}) {
	case reads:
		return "", nil
	case noAnswer:
		return noAnswer, nil
	}
	return "no file of item " + item + " can be read now: this may be the only one there is", nil
}

// readable reports whether the file at path is there, holds something and can be
// read.
func readable(path string) bool {
	if fi, err := storage.Stat(path); err != nil || !fi.Mode().IsRegular() || !filepath.IsAbs(path) {
		return false
	}
	f, err := storage.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	n, _ := f.Read(make([]byte, 1))
	return n == 1
}
