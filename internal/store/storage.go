package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// What the library takes on disk (GraphQL libraryStorage), added up from what
// the catalog has recorded: no file and no folder is read for it. What counts
// is what a title's own sizes count (sizes.go), and each file and each
// package once, whatever names it.
//
// A title's originals are its sources present or superseded, else, of a title
// that has none, its primary file; its package is its packaged row, the first
// of them by id; an extra, while it is not removed, has its package and,
// while its file is there, that file. A package that is being built or was
// replaced, and everything else in the library's folders, has no row here and
// counts nowhere.

// LibraryStorage is what the library takes: the sizes of the packages, of the
// originals kept and of the extras, the movies and shows that take anything,
// and the files and packages the catalog holds without a size, which the
// sizes leave out.
type LibraryStorage struct {
	PackagesBytes, OriginalsBytes, ExtrasBytes int64
	Titles, Unsized                            int
}

// StorageTitle is what a movie or a show takes, a show with its episodes, each
// with its extras: the sizes of its packages and of its originals and extras'
// files, and how many of its files and packages have no size recorded.
type StorageTitle struct {
	ID, Title, Type             string
	Year                        *int32
	PackageBytes, OriginalBytes int64
	Unsized                     int
}

// Which of the library's three sums a file or package counts in. A file that
// is in two of them (one title's original is an extra's file too) counts in
// the first.
const (
	sumOriginals = "1"
	sumPackages  = "2"
	sumExtras    = "3"
)

// storageTables is which of the tables the sums read the catalog has: the
// titles' sources (040), their extras (039) and the files of several names
// (064). Without one there is nothing of it to add up.
type storageTables struct {
	sources, extras, links bool
}

// heldSQL is the common table expressions of both queries. files is one row
// for each file or package of an item: the item, the row's id, the path (null
// when the row names none), the size (null when none is recorded), the sum it
// counts in, whether it is an extra's and whether it is a package. held is
// those of them that are a title's: of a movie, an episode or a track, or an
// extra's. Its row_id is the movie or the show the file counts in the row of,
// null for none (a track, an episode with no show above it), and its file is
// what counts once: the file on disk where the path is one of several names of
// it, else the path, else the row.
func heldSQL(t storageTables) string {
	// A title's originals: its sources that are there.
	originals, noSource := "", ""
	if t.sources {
		originals = `
	SELECT o.item_id, o.id, o.arrivalpath, o.sizebytes, ` + sumOriginals + `, false, false
	FROM ` + SourcesTable + ` o WHERE o.state IN ('present', 'superseded')
	UNION ALL`
		noSource = ` AND f.sourceid IS NULL
		AND NOT EXISTS (SELECT 1 FROM ` + SourcesTable + ` o WHERE o.item_id = f.item_id AND o.state IN ('present', 'superseded'))`
	}
	// Of a title with none, its file (originalBytesOf): the first by id that
	// has a size, else one without, which counts as unsized.
	files := originals + `
	(SELECT DISTINCT ON (f.item_id) f.item_id, f.id, f.path, f.sizebytes, ` + sumOriginals + `, false, false
	FROM com_nalet_katalog_playbackassets f
	WHERE f.isprimary = true AND COALESCE(f.kind, 'primary') = 'primary'` + noSource + `
	ORDER BY f.item_id, (f.sizebytes IS NULL), f.id)
	UNION ALL
	(SELECT DISTINCT ON (a.item_id) a.item_id, a.id, a.path, a.sizebytes, ` + sumPackages + `, false, true
	FROM com_nalet_katalog_playbackassets a WHERE a.kind = 'packaged'
	ORDER BY a.item_id, a.id)`
	if t.extras {
		there := `x.sourcepath IS NOT NULL AND x.state <> 'missing'`
		if t.sources {
			there += ` AND x.sourcedeletedat IS NULL`
		}
		// An extra's package counts with the extras; its file does too while
		// it waits to be packaged, and is an original kept once it has one.
		files += `
	UNION ALL
	SELECT x.item_id, x.id, x.packagepath, x.packagesizebytes, ` + sumExtras + `, true, true
	FROM com_nalet_katalog_itemextras x WHERE x.removedat IS NULL AND x.packagedat IS NOT NULL
	UNION ALL
	SELECT x.item_id, x.id, x.sourcepath, x.sourcesize,
		CASE WHEN x.packagedat IS NULL THEN ` + sumExtras + ` ELSE ` + sumOriginals + ` END, true, false
	FROM com_nalet_katalog_itemextras x WHERE x.removedat IS NULL AND ` + there
	}

	file, links := `COALESCE(f.path, f.ref)`, ""
	if t.links {
		file = `COALESCE(l.file, f.path, f.ref)`
		links = `
	LEFT JOIN ` + FileLinksTable + ` l ON l.path = f.path AND l.sizebytes = f.bytes`
	}
	return `WITH files (item_id, ref, path, bytes, sum, extra, package) AS (` + files + `
), held AS (
	SELECT CASE WHEN lower(i.type) IN ('movie', 'series') THEN i.id
			WHEN lower(p.type) = 'series' THEN p.id
			WHEN lower(g.type) = 'series' THEN g.id END AS row_id,
		(` + file + `) COLLATE "C" AS file, f.bytes, f.sum, f.package
	FROM files f
	JOIN com_nalet_katalog_items i ON i.id = f.item_id
	LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id AND lower(i.type) IN ('season', 'episode')
	LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id AND lower(p.type) = 'season'` + links + `
	WHERE f.extra OR lower(i.type) IN ('movie', 'episode', 'track')
)`
}

// totalsSQL adds up the library: each file and package once, whatever names
// it and however many titles.
func totalsSQL(t storageTables) string {
	// The titles are counted by a group, which hashes: count(DISTINCT) sorts
	// every row of held.
	return heldSQL(t) + `, once AS (SELECT min(sum) AS sum, max(bytes) AS bytes FROM held GROUP BY file)
SELECT COALESCE(sum(bytes) FILTER (WHERE sum = ` + sumPackages + `), 0)::bigint,
	COALESCE(sum(bytes) FILTER (WHERE sum = ` + sumOriginals + `), 0)::bigint,
	COALESCE(sum(bytes) FILTER (WHERE sum = ` + sumExtras + `), 0)::bigint,
	(SELECT count(*) FROM (SELECT 1 FROM held WHERE row_id IS NOT NULL GROUP BY row_id) r),
	count(*) FILTER (WHERE COALESCE(bytes, 0) <= 0)
FROM once`
}

// largestSQL is the movies and shows by what they take, the largest first and
// by id where two take the same, $1 of them from $2. A file counts once in a
// row, and in the row of every title that has it.
func largestSQL(t storageTables) string {
	return heldSQL(t) + `, own AS (
	SELECT row_id, max(bytes) AS bytes, bool_or(package) AS package FROM held WHERE row_id IS NOT NULL GROUP BY row_id, file
), titles AS (
	SELECT row_id, COALESCE(sum(bytes) FILTER (WHERE package), 0)::bigint AS packagebytes,
		COALESCE(sum(bytes) FILTER (WHERE NOT package), 0)::bigint AS originalbytes,
		count(*) FILTER (WHERE COALESCE(bytes, 0) <= 0) AS unsized
	FROM own GROUP BY row_id
), page AS (
	SELECT * FROM titles ORDER BY packagebytes + originalbytes DESC, row_id LIMIT $1 OFFSET $2
)
SELECT page.row_id, i.title, lower(i.type), i.year, page.packagebytes, page.originalbytes, page.unsized
FROM page JOIN com_nalet_katalog_items i ON i.id = page.row_id
ORDER BY page.packagebytes + page.originalbytes DESC, page.row_id`
}

// storageTables reads which of the tables the sums read are in place.
func (s *Store) storageTables(ctx context.Context) (t storageTables, err error) {
	if t.sources, _, err = s.originalsReady(ctx); err != nil {
		return t, err
	}
	if t.extras, err = s.ItemExtrasReady(ctx); err != nil {
		return t, err
	}
	t.links, err = s.FileLinksReady(ctx)
	return t, err
}

// storageWorkMem is what each sort and hash of the two queries may use. Both
// read every recorded size: with the server's usual 4MB nearly every sort and
// hash of a large library spills to disk. With this, at 50,000 titles, the
// grouping by file still does.
const storageWorkMem = "32MB"

// readStorage runs read in a read-only transaction with storageWorkMem and
// without JIT, both of which end with it. The planner costs the two queries
// above jit_above_cost from a catalog of some size on, and compiling one can
// then take longer than it saves (see hasOriginalOf).
func (s *Store) readStorage(ctx context.Context, read func(pgx.Tx) error) error {
	return pgx.BeginTxFunc(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SET LOCAL work_mem = '`+storageWorkMem+`'`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SET LOCAL jit = off`); err != nil {
			return err
		}
		return read(tx)
	})
}

// LibraryStorage adds up what the library takes, as the catalog records it
// now.
func (s *Store) LibraryStorage(ctx context.Context) (LibraryStorage, error) {
	var out LibraryStorage
	t, err := s.storageTables(ctx)
	if err != nil {
		return out, err
	}
	err = s.readStorage(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, totalsSQL(t)).
			Scan(&out.PackagesBytes, &out.OriginalsBytes, &out.ExtrasBytes, &out.Titles, &out.Unsized)
	})
	return out, err
}

// LargestTitles are the movies and shows that take the most, the largest
// first: at most limit (1 to 200, else 50), from offset (below 0 is 0).
func (s *Store) LargestTitles(ctx context.Context, limit, offset int32) ([]StorageTitle, error) {
	t, err := s.storageTables(ctx)
	if err != nil {
		return nil, err
	}
	var out []StorageTitle
	err = s.readStorage(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, largestSQL(t), clampLimit(limit), max(offset, 0))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x StorageTitle
			if err := rows.Scan(&x.ID, &x.Title, &x.Type, &x.Year, &x.PackageBytes, &x.OriginalBytes, &x.Unsized); err != nil {
				return err
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	return out, err
}
