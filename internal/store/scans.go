package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// The scans of a library, and the files each lists (migration 066, change
// L.C6 of the specification).

// ErrNoScans refuses what needs migration 066 on a catalog without it.
var ErrNoScans = errors.New("migration 066 (db/migrations/066_library_scans.sql) is not applied")

// ErrBadCursor refuses a page asked after a cursor that is none of its list's.
var ErrBadCursor = errors.New("after is no cursor of this list and order: pass a page's nextCursor")

// LibraryScansReady reports whether migration 066 is in place: a scan names
// its library and lists its files, one of a library runs at a time, and a
// title's file says when it was last modified and since when it is gone.
func (s *Store) LibraryScansReady(ctx context.Context) (bool, error) {
	if s.scans.Load() {
		return true, nil
	}
	ok, err := libraryScansReady(ctx, s.pool)
	if ok {
		s.scans.Store(true)
	}
	return ok, err
}

func libraryScansReady(ctx context.Context, q querier) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT to_regclass('com_nalet_katalog_scanfiles') IS NOT NULL
		AND to_regclass('idx_scanjobs_running') IS NOT NULL AND to_regclass('idx_playbackassets_path') IS NOT NULL
		AND (SELECT count(*) = 2 FROM pg_attribute WHERE attrelid = to_regclass('com_nalet_katalog_playbackassets')
			AND attname IN ('filemodifiedat', 'missingsince') AND NOT attisdropped)
		AND (SELECT count(*) = 2 FROM pg_trigger WHERE tgname IN ('file_replaced', 'file_given')
			AND tgrelid = to_regclass('com_nalet_katalog_playbackassets'))`).Scan(&ok)
	return ok, err
}

// EnsureLibraryScans applies db/migrations/066_library_scans.sql when any of
// it is missing, on a catalog that has the libraries (061), under the
// migrations' lock, waiting for a table a few seconds at a time
// (applyLockedInTurns): still in use at the end, the next start tries. Without
// it a scan lists nothing, and marks no title whose file is gone.
func (s *Store) EnsureLibraryScans(ctx context.Context) error {
	if ok, err := librariesReady(ctx, s.pool); err != nil || !ok {
		return err
	}
	return s.applyLockedInTurns(ctx, libraryScansReady, migrations.LibraryScans)
}

// StartLibraryScan records a scan of library ("": the one that makes the first
// libraries) that runner starts now, with the scope full. While one of it
// runs, whichever instance of the service runs it, there is no other: started
// is false then, and the answer is the running one.
func (s *Store) StartLibraryScan(ctx context.Context, library string, by model.ScanBy, runner string) (job *model.ScanJob, started bool, err error) {
	// One that ends between the two questions is asked for again.
	for range 10 {
		var id string
		err := insertScan(ctx, s.pool, library, ScanOfAll, by, runner).Scan(&id)
		started = err == nil
		if errors.Is(err, pgx.ErrNoRows) {
			err = s.pool.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_scanjobs
				WHERE COALESCE(library_id, '') = $1 AND status = 'running' AND scope IS NOT NULL`, library).Scan(&id)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
		}
		if err != nil {
			return nil, false, err
		}
		job, err = s.GetScanJob(ctx, id)
		return job, started, err
	}
	return nil, false, fmt.Errorf("a scan of the library %q ended each time one was asked for", library)
}

// ScannedSince reports whether a full scan of the library, one that did not fail,
// began after the scan job ended.
func (s *Store) ScannedSince(ctx context.Context, library, job string) (is bool, err error) {
	err = s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_scanjobs WHERE COALESCE(library_id, '') = $1 AND scope = 'full'
		AND status <> 'failed' AND startedat >= (SELECT finishedat FROM com_nalet_katalog_scanjobs WHERE id = $2))`, library, job).Scan(&is)
	return is, err
}

// The scopes of a scan: every folder of the library, or the reported paths.
const (
	ScanOfAll     = "full"
	ScanOfChanges = "changes"
)

// insertScan writes the job of a scan of library that starts now, and answers
// its id; no row while one of it runs.
func insertScan(ctx context.Context, q querier, library, scope string, by model.ScanBy, runner string) pgx.Row {
	return q.QueryRow(ctx, `INSERT INTO com_nalet_katalog_scanjobs
			(id, source, status, startedat, filesseen, itemsinserted, itemsupdated, runner, heartbeatat,
			 library_id, scope, trigger, startedby, added, changed, gone, passedover, unlisted)
		VALUES (gen_random_uuid()::varchar, 'nfs', 'running', now(), 0, 0, 0, $1, now(),
			NULLIF($2, ''), $5, $3, left($4, 255), 0, 0, 0, 0, 0)
		ON CONFLICT DO NOTHING RETURNING id`, runner, library, by.Trigger, by.StartedBy, scope)
}

// ScanRuns is a word of the scan job id's scanner, as BeatScanJob is one, and
// says whether the job still runs: one the reaper took for lost runs no more,
// and its scanner stops.
func (s *Store) ScanRuns(ctx context.Context, id string) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_scanjobs SET heartbeatat = now()
		WHERE id = $1 AND status = 'running'`, id)
	return tag.RowsAffected() > 0 || err != nil, err
}

// FailScansOf fails, saying reason, the scan jobs runner runs, as it stops, and
// returns how many.
func (s *Store) FailScansOf(ctx context.Context, runner, reason string) (int, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_scanjobs SET status = 'failed', finishedat = now(), errormessage = $2
		WHERE status = 'running' AND runner = $1`, runner, reason)
	if undefinedColumn(err) {
		return 0, nil
	}
	return int(tag.RowsAffected()), err
}

// ScanFile is a file of a scan: Folder the folder of the library it lies in
// ("" the default folder), Path its path inside it, Outcome, Kind and Reason
// what happened (model.ScanAdded and the others), ItemID its title. Title is
// that title's name as it is now, read alone.
type ScanFile struct {
	Folder, Path, Outcome, Kind string
	Reason, ItemID, Title       *string
	n                           int32
}

// File is the file as the column file of a scan's files has it: Path, and
// after its folder for a file of an added folder (archive:/films/…).
func (f ScanFile) File() string {
	if f.Folder == "" {
		return f.Path
	}
	return strings.TrimSuffix(f.Folder, "/") + "/" + f.Path
}

// ScanCounts are how many files a scan met, added, found changed, found gone
// and passed over, and how many of these its list does not hold.
type ScanCounts struct {
	Seen, Added, Changed, Gone, PassedOver, Unlisted int32
}

// ListScanFiles writes files, the scan's from its place from on, and its
// counts so far. It writes nothing of a scan that runs no more, and says so.
func (s *Store) ListScanFiles(ctx context.Context, id string, c ScanCounts, from int32, files []ScanFile) (runs bool, err error) {
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_scanjobs SET filesseen = $2, added = $3, changed = $4, gone = $5,
			passedover = $6, unlisted = $7 WHERE id = $1 AND status = 'running'`, id, c.Seen, c.Added, c.Changed, c.Gone,
			c.PassedOver, c.Unlisted)
		if runs = tag.RowsAffected() > 0; err != nil || !runs || len(files) == 0 {
			return err
		}
		_, err = tx.CopyFrom(ctx, pgx.Identifier{"com_nalet_katalog_scanfiles"},
			[]string{"scanjob_id", "n", "folder", "path", "outcome", "kind", "reason", "item_id"},
			pgx.CopyFromSlice(len(files), func(i int) ([]any, error) {
				f := files[i]
				var folder *string
				if f.Folder != "" {
					folder = &f.Folder
				}
				return []any{id, from + int32(i), folder, f.Path, f.Outcome, f.Kind, f.Reason, f.ItemID}, nil
			}))
		return err
	})
	return runs, err
}

// EndScan stamps the scan job id with how it ended, its counts and its report.
// One that runs no more, as the reaper or a stop of the service failed it,
// stays as it is.
func (s *Store) EndScan(ctx context.Context, id string, c ScanCounts, r ScanJobResult) error {
	report, err := reportOf(r)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE com_nalet_katalog_scanjobs SET status = $2, finishedat = now(), errormessage = $3,
		filesseen = $4, itemsinserted = $5, itemsupdated = $6, report = $7::jsonb,
		added = $8, changed = $9, gone = $10, passedover = $11, unlisted = $12
		WHERE id = $1 AND status = 'running'`, id, r.Status, r.ErrorMessage, c.Seen, r.ItemsInserted, r.ItemsUpdated, report,
		c.Added, c.Changed, c.Gone, c.PassedOver, c.Unlisted)
	return err
}

// FileMark is what a scan found of a title's file: its size and when it was
// last modified.
type FileMark struct {
	AssetID, Path string
	Size          int64
	ModifiedAt    time.Time
}

// FirstMarks keeps of files a scan met for the first time since migration 066
// their size and when they were last modified. No title is marked changed.
func (s *Store) FirstMarks(ctx context.Context, marks []FileMark) error {
	if len(marks) == 0 {
		return nil
	}
	// In one order, so that two scans never wait for each other's rows.
	slices.SortFunc(marks, func(a, b FileMark) int { return strings.Compare(a.AssetID, b.AssetID) })
	ids, paths, sizes, times := make([]string, len(marks)), make([]string, len(marks)), make([]int64, len(marks)), make([]time.Time, len(marks))
	for i, m := range marks {
		ids[i], paths[i], sizes[i], times[i] = m.AssetID, m.Path, m.Size, m.ModifiedAt
	}
	_, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets a SET filemodifiedat = m.at, sizebytes = m.size
		FROM unnest($1::text[], $2::text[], $3::bigint[], $4::timestamptz[]) AS m(id, path, size, at)
		WHERE a.id = m.id AND a.path = m.path AND a.filemodifiedat IS NULL`, ids, paths, sizes, times)
	return err
}

// KnownFile is a title's file as the catalog holds it.
type KnownFile struct{ AssetID, ItemID, Path string }

// FilesOfLibrary are, by asset and at most limit of them after the asset
// after, the files of the library's titles under dir that are not marked gone.
// last is the asset to go on after, "" when there is none more.
func (s *Store) FilesOfLibrary(ctx context.Context, library, dir, after string, limit int) (files []KnownFile, last string, err error) {
	// The page is cut before the folder is asked, so that a page of another
	// folder's files ends too.
	rows, err := s.pool.Query(ctx, `SELECT id, item_id, path, here FROM (
			SELECT a.id, a.item_id, a.path, a.missingsince IS NULL AND starts_with(a.path, $2) AS here
			FROM com_nalet_katalog_playbackassets a JOIN com_nalet_katalog_items i ON i.id = a.item_id
			WHERE i.library_id = $1 AND a.isprimary AND COALESCE(a.kind, 'primary') = 'primary' AND a.id > $3
			ORDER BY a.id LIMIT $4) p ORDER BY id`, library, dirPrefix(dir), after, limit)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var f KnownFile
		var here bool
		if err := rows.Scan(&f.AssetID, &f.ItemID, &f.Path, &here); err != nil {
			return nil, "", err
		}
		n++
		last = f.AssetID
		if here {
			files = append(files, f)
		}
	}
	if n < limit {
		last = ""
	}
	return files, last, rows.Err()
}

// MarkMissing marks files, which a full walk did not meet, as gone since now,
// for the scan job id, "" for none: none of a scan that runs no more. It
// answers those it marked. The title stays as it is, its modifiedat too.
func (s *Store) MarkMissing(ctx context.Context, id string, files []KnownFile) ([]KnownFile, error) {
	ids, paths := make([]string, len(files)), make([]string, len(files))
	for i, f := range files {
		ids[i], paths[i] = f.AssetID, f.Path
	}
	rows, err := s.pool.Query(ctx, `UPDATE com_nalet_katalog_playbackassets a SET missingsince = now()
		FROM unnest($1::text[], $2::text[]) AS m(id, path)
		WHERE a.id = m.id AND a.path = m.path AND a.missingsince IS NULL
			AND ($3 = '' OR EXISTS (SELECT 1 FROM com_nalet_katalog_scanjobs j WHERE j.id = $3 AND j.status = 'running'))
		RETURNING a.id, a.item_id, a.path`, ids, paths, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (f KnownFile, err error) {
		return f, row.Scan(&f.AssetID, &f.ItemID, &f.Path)
	})
}

// FileIsBack takes the mark of a file that is gone off the title item when its
// file lies at its path again: whoever hands that file over need not wait for
// the next scan. A file that is not there keeps the mark.
func (s *Store) FileIsBack(ctx context.Context, item string) error {
	if ok, err := s.LibraryScansReady(ctx); err != nil || !ok {
		return err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, item_id, path FROM com_nalet_katalog_playbackassets
		WHERE item_id = $1 AND missingsince IS NOT NULL`, item)
	if err != nil {
		return err
	}
	files, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (f KnownFile, err error) {
		return f, row.Scan(&f.AssetID, &f.ItemID, &f.Path)
	})
	if err != nil {
		return err
	}
	for _, f := range files {
		if fi, err := storage.Stat(f.Path); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		if _, err := s.pool.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets SET missingsince = NULL
			WHERE id = $1 AND path = $2`, f.AssetID, f.Path); err != nil {
			return err
		}
	}
	return nil
}

// MissingSince is since when the files of the assets ids are gone, by asset;
// none that is there, and none on a catalog without migration 066.
func (s *Store) MissingSince(ctx context.Context, ids []string) (map[string]time.Time, error) {
	if ok, err := s.LibraryScansReady(ctx); err != nil || !ok {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT id, missingsince FROM com_nalet_katalog_playbackassets
		WHERE id = ANY($1) AND missingsince IS NOT NULL`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id string
		var at time.Time
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out[id] = at
	}
	return out, rows.Err()
}

// missingFilter is the SQL condition of a list's filter on the title whose id
// is the column id: the titles whose file is gone (missing), or the others.
// The file is the title's own, the asset whose PlaybackAsset.missingSince the
// scans set: a series or a season has none, also when an episode's is gone.
func missingFilter(id string, missing bool) string {
	not := "NOT "
	if missing {
		not = ""
	}
	return not + `EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets gone
		WHERE gone.item_id = ` + id + ` AND gone.isprimary AND gone.missingsince IS NOT NULL)`
}

// missingWhere is the condition items and titles filter by missing with, ""
// for none. A catalog without migration 066 marked no file: every title is
// among the others, and none is gone.
func (s *Store) missingWhere(ctx context.Context, id string, missing bool) (string, error) {
	switch ready, err := s.LibraryScansReady(ctx); {
	case err != nil:
		return "", err
	case ready:
		return missingFilter(id, missing), nil
	case missing:
		return "false", nil
	}
	return "", nil
}

// LibraryName is the name of the library id, also of one that is deleted; ""
// when there never was one.
func (s *Store) LibraryName(ctx context.Context, id string) (name string, err error) {
	err = s.pool.QueryRow(ctx, `SELECT name FROM com_nalet_katalog_libraries WHERE id = $1`, id).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return name, err
}

// TitlesMissing counts the library's movies, or its series, that have a file
// that is gone.
func (s *Store) TitlesMissing(ctx context.Context, library string) (int32, error) {
	if ok, err := s.LibraryScansReady(ctx); err != nil || !ok {
		return 0, err
	}
	var n int32
	err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT CASE WHEN lower(btrim(i.type)) = 'movie' THEN i.id
			WHEN lower(btrim(p.type)) = 'series' THEN p.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END)::int
		FROM com_nalet_katalog_playbackassets a
		JOIN com_nalet_katalog_items i ON i.id = a.item_id
		LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		WHERE i.library_id = $1 AND a.isprimary AND a.missingsince IS NOT NULL`, library).Scan(&n)
	return n, err
}

// LastScan is the library's scan that runs (running), or the one that ended
// last; nil when there is none.
func (s *Store) LastScan(ctx context.Context, library string, running bool) (*model.ScanJob, error) {
	if ok, err := s.LibraryScansReady(ctx); err != nil || !ok {
		return nil, err
	}
	var x model.ScanJob
	// The scan is picked by its id and read after: scanJobRead makes JSON of
	// the whole row, the report too, which would be done of every scan of the
	// library to find the one.
	err := scanReportedJob(s.pool.QueryRow(ctx, `SELECT `+scanJobRead+` FROM com_nalet_katalog_scanjobs j
		WHERE j.id = (SELECT id FROM com_nalet_katalog_scanjobs
			WHERE library_id = $1 AND scope IS NOT NULL AND (status = 'running') = $2
			ORDER BY COALESCE(finishedat, startedat) DESC NULLS LAST, id LIMIT 1)`, library, running), &x)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &x, err
}

// ScanFilter is which scans a page holds, "" and false for every one, and in
// what order. By and State are the lowercase words of the specification,
// Changes the scans that added, changed, lost or passed over a file, and Sort
// one of scanSorts, "" the newest first.
type ScanFilter struct {
	Library, By, State string
	Changes            bool
	Sort               string
	Descending         bool
	First              int32
	After              string
}

// scanSorts are the values the scans can be ordered by, each a number.
var scanSorts = map[string]string{
	"when":    "COALESCE(extract(epoch FROM j.startedat), 0)::float8",
	"added":   "COALESCE(j.added, 0)::float8",
	"changed": "COALESCE(j.changed, 0)::float8",
	"gone":    "COALESCE(j.gone, 0)::float8",
	"passed":  "COALESCE(j.passedover, 0)::float8",
	// One that runs has taken none yet, so that it keeps its place.
	"took": "COALESCE(extract(epoch FROM j.finishedat - j.startedat), 0)::float8",
}

// scansBy are the triggers a filter by what started a scan holds.
var scansBy = map[string][]string{
	"admin": {"admin", "folder"}, "schedule": {"schedule", "nightly"}, "watch": {"watch", "startup"},
}

// pageCursor is where a page of a list ended: the order, and the last row's
// value in it and its id.
type pageCursor struct {
	Order string  `json:"o"`
	Value float64 `json:"v,omitempty"`
	Text  string  `json:"t,omitempty"`
	ID    string  `json:"i"`
}

func (c pageCursor) String() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func readCursor(after, order string) (*pageCursor, error) {
	if after == "" {
		return nil, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(after)
	if err != nil {
		return nil, ErrBadCursor
	}
	var c pageCursor
	if json.Unmarshal(b, &c) != nil || c.Order != order {
		return nil, ErrBadCursor
	}
	return &c, nil
}

// pageSize is how many rows a page holds: 1 to 200, 50 without a number.
func pageSize(first int32) int32 {
	if first <= 0 {
		return 50
	}
	return min(first, 200)
}

// Scans is a page of the scans of f, with how many there are and the cursor of
// the next page, nil on the last.
func (s *Store) Scans(ctx context.Context, f ScanFilter) (out []*model.ScanJob, total int32, next *string, err error) {
	if ok, err := s.LibraryScansReady(ctx); err != nil || !ok {
		return nil, 0, nil, errors.Join(err, map[bool]error{true: ErrNoScans}[err == nil])
	}
	if f.Sort == "" {
		f.Sort, f.Descending = "when", true
	}
	value, ok := scanSorts[f.Sort]
	if !ok {
		return nil, 0, nil, fmt.Errorf("scans are not ordered by %q", f.Sort)
	}
	order := f.Sort + "/" + strconv.FormatBool(f.Descending)
	after, err := readCursor(f.After, order)
	if err != nil {
		return nil, 0, nil, err
	}
	where, args := `($1 = '' OR j.library_id = $1) AND ($2 = '' OR j.status = $2) AND ($3::text[] IS NULL OR j.trigger = ANY($3))
		AND (NOT $4 OR COALESCE(j.added, 0) + COALESCE(j.changed, 0) + COALESCE(j.gone, 0) + COALESCE(j.passedover, 0) > 0)`,
		[]any{f.Library, f.State, scansBy[f.By], f.Changes}
	if err := s.pool.QueryRow(ctx, `SELECT count(*)::int FROM com_nalet_katalog_scanjobs j WHERE `+where, args...).Scan(&total); err != nil {
		return nil, 0, nil, err
	}
	way, past := "ASC", ">"
	if f.Descending {
		way, past = "DESC", "<"
	}
	if after != nil {
		where += fmt.Sprintf(` AND (%s, j.id) %s ($6::float8, $7)`, value, past)
		args = append(args, after.Value, after.ID)
	}
	size := pageSize(f.First)
	args = slices.Insert(args, 4, any(size+1))
	// The page is picked by id first, and only its rows are read: scanJobRead
	// makes JSON of the whole row, the report too, which would be done of every
	// scan that matches before they are sorted.
	rows, err := s.pool.Query(ctx, `SELECT `+scanJobRead+`, p.value FROM (SELECT j.id, `+value+` AS value
			FROM com_nalet_katalog_scanjobs j WHERE `+where+`
			ORDER BY value `+way+`, j.id `+way+` LIMIT $5) p
		JOIN com_nalet_katalog_scanjobs j ON j.id = p.id
		ORDER BY p.value `+way+`, p.id `+way, args...)
	if err != nil {
		return nil, 0, nil, err
	}
	defer rows.Close()
	var values []float64
	for rows.Next() {
		var x model.ScanJob
		var v float64
		if err := scanReportedJob(rows, &x, &v); err != nil {
			return nil, 0, nil, err
		}
		out, values = append(out, &x), append(values, v)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, nil, err
	}
	if len(out) > int(size) {
		out = out[:size]
		c := pageCursor{Order: order, Value: values[size-1], ID: out[size-1].ID}.String()
		next = &c
	}
	return out, total, next, nil
}

// ScanFileFilter is which files of the scan a page holds: Show one outcome,
// "" every one, and Search words their paths hold. AtOnce is the size of a page
// for a reader of every file, 0 for First of them.
type ScanFileFilter struct {
	Scan, Show, Search string
	First, AtOnce      int32
	After              string
}

// scanFilesWhere is the condition of f on a scan's files, and its arguments.
func scanFilesWhere(f ScanFileFilter) (string, []any) {
	words := []string{}
	for _, w := range strings.Fields(f.Search) {
		words = append(words, "%"+strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(w)+"%")
	}
	return `f.scanjob_id = $1 AND ($2 = '' OR f.outcome = $2) AND NOT EXISTS (SELECT 1 FROM unnest($3::text[]) AS w(word)
		WHERE concat_ws('/', f.folder, f.path) NOT ILIKE w.word)`, []any{f.Scan, f.Show, words}
}

// CountScanFiles counts the files of f.
func (s *Store) CountScanFiles(ctx context.Context, f ScanFileFilter) (n int32, err error) {
	where, args := scanFilesWhere(f)
	err = s.pool.QueryRow(ctx, `SELECT count(*)::int FROM com_nalet_katalog_scanfiles f WHERE `+where, args...).Scan(&n)
	return n, err
}

// ScanFiles is a page of the files of f by their paths, and the cursor of the
// next page, nil on the last.
func (s *Store) ScanFiles(ctx context.Context, f ScanFileFilter) (out []ScanFile, next *string, err error) {
	after, err := readCursor(f.After, "path")
	if err != nil {
		return nil, nil, err
	}
	where, args := scanFilesWhere(f)
	size := pageSize(f.First)
	if f.AtOnce > 0 {
		size = f.AtOnce
	}
	args = append(args, size+1)
	const by = `left(f.path, 500) COLLATE "C", f.path COLLATE "C", f.n`
	if after != nil {
		n, err := strconv.ParseInt(after.ID, 10, 32)
		if err != nil {
			return nil, nil, ErrBadCursor
		}
		where += ` AND (` + by + `) > (left($5, 500) COLLATE "C", $5 COLLATE "C", $6::int)`
		args = append(args, after.Text, int32(n))
	}
	rows, err := s.pool.Query(ctx, `SELECT COALESCE(p.folder, ''), p.path, p.outcome, p.kind, p.reason, p.item_id, i.title, p.n FROM (
			SELECT * FROM com_nalet_katalog_scanfiles f WHERE `+where+` ORDER BY `+by+` LIMIT $4) p
		LEFT JOIN com_nalet_katalog_items i ON i.id = p.item_id
		ORDER BY p.path COLLATE "C", p.n`, args...)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var x ScanFile
		if err := rows.Scan(&x.Folder, &x.Path, &x.Outcome, &x.Kind, &x.Reason, &x.ItemID, &x.Title, &x.n); err != nil {
			return nil, nil, err
		}
		if x.Reason == nil {
			x.Reason = model.ScanSentence(x.Kind, x.Title)
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if len(out) > int(size) {
		out = out[:size]
		last := out[size-1]
		c := pageCursor{Order: "path", Text: last.Path, ID: strconv.Itoa(int(last.n))}.String()
		next = &c
	}
	return out, next, nil
}

// How long the scans are kept: ScansKept days, and the last ScansKeptOfEach of
// each library that is there, of those of no library, and of those from before
// migration 066, which tell an install that was there before (ScanTimes).
const (
	ScansKept       = 90 * 24 * time.Hour
	ScansKeptOfEach = 20
)

// DropOldScans deletes the scans kept long enough, each with its files first,
// at most batch rows in a transaction, and answers how many scans went. pause
// is waited between two of them.
func (s *Store) DropOldScans(ctx context.Context, batch int, pause time.Duration) (int, error) {
	if ok, err := s.LibraryScansReady(ctx); err != nil || !ok {
		return 0, err
	}
	dropped := 0
	for {
		rows, err := s.pool.Query(ctx, `SELECT o.id FROM (
				SELECT j.id, j.library_id, j.status, COALESCE(j.finishedat, j.startedat) AS at,
					row_number() OVER (PARTITION BY j.library_id, j.scope IS NULL ORDER BY j.startedat DESC NULLS LAST, j.id) AS place
				FROM com_nalet_katalog_scanjobs j) o
			WHERE o.status IN ('done', 'failed') AND o.at < localtimestamp - make_interval(secs => $1::float8)
				AND (o.place > $2 OR o.library_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries l
					WHERE l.id = o.library_id AND l.deletedat IS NULL))
			ORDER BY o.at LIMIT 100`, ScansKept.Seconds(), ScansKeptOfEach)
		if err != nil {
			return dropped, err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || len(ids) == 0 {
			return dropped, err
		}
		for {
			tag, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_scanfiles WHERE ctid = ANY(ARRAY(
				SELECT ctid FROM com_nalet_katalog_scanfiles WHERE scanjob_id = ANY($1) LIMIT $2))`, ids, batch)
			if err != nil {
				return dropped, err
			}
			if tag.RowsAffected() == 0 {
				break
			}
			select {
			case <-ctx.Done():
				return dropped, ctx.Err()
			case <-time.After(pause):
			}
		}
		tag, err := s.pool.Exec(ctx, `DELETE FROM com_nalet_katalog_scanjobs WHERE id = ANY($1)`, ids)
		if err != nil {
			return dropped, err
		}
		dropped += int(tag.RowsAffected())
	}
}
