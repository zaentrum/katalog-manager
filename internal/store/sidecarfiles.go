package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/db/migrations"
	"github.com/zaentrum/katalog-manager/internal/details"
)

// The files beside a title (migration 071), which of a title's fields an admin
// set by hand, what a title is called apart from its files, and whose genres
// were a file's that gives them no more.

const (
	sidecarFilesTable = "com_nalet_katalog_sidecarfiles"
	handFieldsTable   = "com_nalet_katalog_handfields"
	beforeFilesTable  = "com_nalet_katalog_beforefiles"
	genresGoneTable   = "com_nalet_katalog_genresgone"
)

// SidecarDetails is the role of a title's details file.
const SidecarDetails = "details"

// HandSortTitle names a sort title an admin set by hand, among the fields set
// by hand. No file gives a sort title; a file's title brings one along.
const HandSortTitle = "sorttitle"

// SidecarFile is the record of a file beside a title.
type SidecarFile struct {
	ItemID, Role, Path string
	Size               int64
	// Modified is when the file was last modified as it was read; nil: it
	// is read again.
	Modified *time.Time
	ReadAt   time.Time
	Readable bool
	// PlainText says that it is no XML at all, such as a note of a release
	// under a details file's name.
	PlainText bool
	// Gave is what a details file gave; of one that can no longer be read,
	// what it gave before.
	Gave details.Gave
}

// EnsureSidecarFiles applies db/migrations/071_sidecar_files.sql when it is
// missing, waiting for the genres' link table, which it indexes, a few seconds
// at a time, as the table's writers wait behind it (applyLockedInTurns): still
// written at the end, the next start tries. Without it no file beside a title
// is read.
func (s *Store) EnsureSidecarFiles(ctx context.Context) error {
	return s.applyLockedInTurns(ctx, sidecarFilesReady, migrations.SidecarFiles)
}

// SidecarFilesReady reports whether migration 071 is in place.
func (s *Store) SidecarFilesReady(ctx context.Context, q Querier) (bool, error) {
	if s.sidecars.Load() {
		return true, nil
	}
	ok, err := sidecarFilesReady(ctx, q)
	if ok {
		s.sidecars.Store(true)
	}
	return ok, err
}

func sidecarFilesReady(ctx context.Context, q querier) (ok bool, err error) {
	err = q.QueryRow(ctx, `SELECT to_regclass($1::text) IS NOT NULL AND to_regclass($2::text) IS NOT NULL
		AND to_regclass($3::text) IS NOT NULL AND to_regclass($4::text) IS NOT NULL`,
		sidecarFilesTable, handFieldsTable, beforeFilesTable, genresGoneTable).Scan(&ok)
	return ok, err
}

const sidecarCols = "item_id, role, path, COALESCE(sizebytes, 0), modifiedat, readat, readable, plaintext, gave"

func sidecarRows(ctx context.Context, q querier, where string, args ...any) ([]SidecarFile, error) {
	rows, err := q.Query(ctx, `SELECT `+sidecarCols+` FROM `+sidecarFilesTable+` `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SidecarFile
	for rows.Next() {
		var f SidecarFile
		var gave []byte
		if err := rows.Scan(&f.ItemID, &f.Role, &f.Path, &f.Size, &f.Modified, &f.ReadAt, &f.Readable, &f.PlainText,
			&gave); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(gave, &f.Gave); err != nil {
			f.Gave, f.Modified = details.Gave{}, nil // read again
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SidecarFilesOf is the records of the files beside the item, by role and path.
func (s *Store) SidecarFilesOf(ctx context.Context, q Querier, itemID string) ([]SidecarFile, error) {
	return sidecarRows(ctx, q, `WHERE item_id = $1 ORDER BY role, path COLLATE "C"`, itemID)
}

// DetailsFileStates is the records of the details files without what they gave,
// by item: of every item, or of itemID alone. It is what tells a scan which
// files to read.
func (s *Store) DetailsFileStates(ctx context.Context, itemID string) (map[string][]SidecarFile, error) {
	rows, err := s.pool.Query(ctx, `SELECT item_id, path, COALESCE(sizebytes, 0), modifiedat, readable, plaintext
		FROM `+sidecarFilesTable+` WHERE role = $1 AND ($2 = '' OR item_id = $2)`, SidecarDetails, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]SidecarFile{}
	for rows.Next() {
		f := SidecarFile{Role: SidecarDetails}
		if err := rows.Scan(&f.ItemID, &f.Path, &f.Size, &f.Modified, &f.Readable, &f.PlainText); err != nil {
			return nil, err
		}
		out[f.ItemID] = append(out[f.ItemID], f)
	}
	return out, rows.Err()
}

// DetailsGive is what the details files among records give together, the first
// by path winning where several give a field (a show in several folders).
func DetailsGive(records []SidecarFile) details.Gave {
	sorted := slices.Clone(records)
	slices.SortFunc(sorted, func(a, b SidecarFile) int { return strings.Compare(a.Path, b.Path) })
	var all []details.Gave
	for _, f := range sorted {
		if f.Role == SidecarDetails {
			all = append(all, f.Gave)
		}
	}
	return details.Merge(all...)
}

// PutDetails keeps the records put of the item's details files, forgets those
// of the paths drop, and gives the item what its files now give, in one
// transaction with the item's row locked, so that no enrichment writes
// between. A locked title is not written, and keeps the records of files that
// went, until it is given back. A field an admin set by hand is not written. It
// answers the fields the files gave before and give no more, and that nothing
// else holds: those are enrichment's again, a title and a year after they have
// what they are called apart from the files. Genres the files give no more are
// noted (GenresGone). The ids the files give become the title's
// (FollowFileIDs), and where a movie or a series that was looked up already
// is to be looked up by them, its tmdb step waits again and the answer names
// AskIDs.
func (s *Store) PutDetails(ctx context.Context, itemID string, put []SidecarFile, drop []string) (lost []string, err error) {
	err = Again(func() error {
		lost, err = s.putDetails(ctx, itemID, put, drop)
		return err
	})
	return lost, err
}

func (s *Store) putDetails(ctx context.Context, itemID string, put []SidecarFile, drop []string) ([]string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var locked bool
	var typ string
	err = tx.QueryRow(ctx, `SELECT COALESCE(metadatalocked, false), type FROM com_nalet_katalog_items
		WHERE id = $1 FOR UPDATE`, itemID).Scan(&locked, &typ)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil // the title went meanwhile
	}
	if err != nil {
		return nil, err
	}
	// A locked title takes no id of a file, also where fields of it were given
	// back.
	takesIDs := !locked
	of := `WHERE item_id = $1 AND role = $2`
	had, err := sidecarRows(ctx, tx, of, itemID, SidecarDetails)
	if err != nil {
		return nil, err
	}
	before := DetailsGive(had).Fields()
	hand, err := handFieldsOf(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	// A lock keeps the title's texts as fields set by hand each (migration 076):
	// one given back since is the file's again, and the lock keeps the rest.
	fields, err := s.TitleFieldsReady(ctx, tx)
	if err != nil {
		return nil, err
	}
	back := map[string]bool{}
	if locked && fields {
		if back, err = s.BackOfLocked(ctx, tx, itemID); err != nil {
			return nil, err
		}
	}
	partly := locked && fields && (len(back) > 0 || !lockKeepsAll(hand))
	locked = locked && !partly
	if len(drop) > 0 && !locked {
		if _, err := tx.Exec(ctx, `DELETE FROM `+sidecarFilesTable+` WHERE item_id = $1 AND role = $2 AND path = ANY($3)`,
			itemID, SidecarDetails, drop); err != nil {
			return nil, err
		}
	}
	for _, f := range put {
		gave, err := json.Marshal(f.Gave)
		if err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO `+sidecarFilesTable+`
			(item_id, role, path, sizebytes, modifiedat, readat, readable, plaintext, gave)
			VALUES ($1, $2, $3, $4, $5, now(), $6, $7, $8::jsonb)
			ON CONFLICT (item_id, role, path) DO UPDATE SET sizebytes = excluded.sizebytes, modifiedat = excluded.modifiedat,
				readat = excluded.readat, readable = excluded.readable, plaintext = excluded.plaintext,
				gave = CASE WHEN excluded.readable THEN excluded.gave ELSE `+sidecarFilesTable+`.gave END`,
			itemID, SidecarDetails, f.Path, f.Size, f.Modified, f.Readable, f.PlainText, string(gave)); err != nil {
			return nil, err
		}
	}
	has, err := sidecarRows(ctx, tx, of, itemID, SidecarDetails)
	if err != nil {
		return nil, err
	}
	gave := DetailsGive(has)
	// The genres that are the item's are noted as a file's that is gone, also
	// of a locked title, whose file may be put right before it is given back.
	switch {
	case len(gave.Genres) > 0:
		err = forgetGenresGone(ctx, tx, itemID)
	case before[details.Genres] && !hand[details.Genres]:
		_, err = tx.Exec(ctx, `INSERT INTO `+genresGoneTable+` (item_id) VALUES ($1) ON CONFLICT DO NOTHING`, itemID)
	}
	if err != nil {
		return nil, err
	}
	if locked {
		return nil, tx.Commit(ctx)
	}
	if partly {
		hand[details.Rating] = true
		for _, f := range backOfLocked {
			hand[f] = hand[f] || !back[f]
		}
	}
	// A show is found again by the name it was made under: one without keeps
	// the name it has as that, before a file renames it.
	if typ == "series" && gave.Title != "" && !hand[details.Title] {
		if err := keepScanTitle(ctx, tx, itemID, hand); err != nil {
			return nil, err
		}
	}
	if err := writeDetails(ctx, tx, itemID, gave, hand); err != nil {
		return nil, err
	}
	lost, err := nameAgain(ctx, tx, itemID, gave, hand)
	if err != nil {
		return nil, err
	}
	if fields {
		if err := noteFiles(ctx, tx, itemID, gave, hand); err != nil {
			return nil, err
		}
	}
	after := gave.Fields()
	for field := range before {
		if !after[field] && !hand[field] {
			lost = append(lost, field)
		}
	}
	if takesIDs {
		ask, err := s.lookUpByIDs(ctx, tx, itemID, typ, gave.IDs)
		if err != nil {
			return nil, err
		}
		if ask {
			lost = append(lost, AskIDs)
		}
	}
	slices.Sort(lost)
	return slices.Compact(lost), tx.Commit(ctx)
}

// lookUpByIDs gives the item the ids gave of its files, in tx, and reports
// whether it is to be looked up again by them: a movie or a series that was
// looked up, whose ids changed or name what only TMDB can tell. Its tmdb step
// waits again, so that a look-up that does not happen now is not lost. One not
// looked up yet is looked up by them when it is.
func (s *Store) lookUpByIDs(ctx context.Context, tx pgx.Tx, itemID, typ string, gave map[string]string) (bool, error) {
	did, err := s.FollowFileIDs(ctx, tx, itemID, typ, gave)
	if err != nil || typ == "episode" || !did.Changed && !did.Ask {
		return false, err
	}
	tag, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending', startedat = NULL,
			finishedat = NULL, error = NULL, modifiedat = now()
		WHERE item_id = $1 AND step = 'tmdb' AND status IN ('done', 'skipped', 'failed')`, itemID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// noteFiles gives the item, in tx, the original title gave gives, and notes that
// the fields it gives and no admin set are the files' (migration 076). An
// original title the files gave and give no more goes, and a name or a year that
// did is noted as nobody's: writeDetails and nameAgain wrote the item before.
func noteFiles(ctx context.Context, tx pgx.Tx, itemID string, gave details.Gave, hand map[string]bool) error {
	if !hand[details.OriginalTitle] {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET originaltitle = NULLIF($2::text, ''), modifiedat = now()
			WHERE id = $1 AND COALESCE(originaltitle, '') <> $2::text AND ($2::text <> '' OR fieldsources->>'originaltitle' = 'FILES')`,
			itemID, gave.OriginalTitle); err != nil {
			return err
		}
	}
	given := gave.Fields()
	given[HandSortTitle] = given[details.Title]
	now, gone := map[string]FieldSource{}, []string{}
	for _, f := range notedFields {
		switch {
		case hand[f] || f == HandSortTitle && hand[details.Title]:
		case given[f]:
			now[f] = SourceFiles
		case f != details.Description && f != details.Genres:
			gone = append(gone, f)
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items i SET fieldsources = i.fieldsources - ARRAY(
			SELECT n.key FROM jsonb_each_text(i.fieldsources) n WHERE n.key = ANY($2) AND n.value = 'FILES')
		WHERE i.id = $1 AND EXISTS (SELECT 1 FROM jsonb_each_text(i.fieldsources) n WHERE n.key = ANY($2) AND n.value = 'FILES')`,
		itemID, gone); err != nil {
		return err
	}
	return NoteFieldSources(ctx, tx, itemID, now)
}

// keepScanTitle keeps, in tx, the sort title of a series without a scan title
// as its scan title. Without the column for one (migration 046) the file does
// not name the series: its title counts as set by hand.
func keepScanTitle(ctx context.Context, tx pgx.Tx, itemID string, hand map[string]bool) error {
	ready, err := seriesScanTitleReady(ctx, tx)
	if err != nil {
		return err
	}
	if !ready {
		hand[details.Title] = true
		return nil
	}
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET scantitle = lower(COALESCE(NULLIF(sorttitle, ''), title))
		WHERE id = $1 AND scantitle IS NULL`, itemID)
	return err
}

// writeDetails gives the item, in tx, the fields gave gives and no admin set by
// hand. A title that has them already is not written. Before a file first names
// the title or dates it, what it was called and dated is kept, and with it what
// the file gave.
func writeDetails(ctx context.Context, tx pgx.Tx, itemID string, gave details.Gave, hand map[string]bool) error {
	var title, sort, description *string
	var year *int32
	var rating *float64
	if gave.Title != "" && !hand[details.Title] {
		title = &gave.Title
		if !hand[HandSortTitle] {
			lower := strings.ToLower(gave.Title)
			sort = &lower
		}
	}
	if !hand[details.Year] {
		year = gave.Year
	}
	if gave.Description != "" && !hand[details.Description] {
		description = &gave.Description
	}
	if !hand[details.Rating] {
		rating = gave.Rating
	}
	if title != nil || year != nil {
		if _, err := tx.Exec(ctx, `INSERT INTO `+beforeFilesTable+` (item_id, title, sorttitle, year)
			SELECT id, title, sorttitle, year FROM com_nalet_katalog_items WHERE id = $1
			ON CONFLICT (item_id) DO NOTHING`, itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE `+beforeFilesTable+`
			SET filetitle = COALESCE($2::text, filetitle), filesorttitle = COALESCE($3::text, filesorttitle),
				fileyear = COALESCE($4::int, fileyear)
			WHERE item_id = $1 AND (filetitle, filesorttitle, fileyear) IS DISTINCT FROM
				(COALESCE($2::text, filetitle), COALESCE($3::text, filesorttitle), COALESCE($4::int, fileyear))`,
			itemID, title, sort, year); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET
			title = COALESCE($2::text, title), sorttitle = COALESCE($3::text, sorttitle), year = COALESCE($4::int, year),
			description = COALESCE($5::text, description), rating = COALESCE($6::numeric(3,1), rating), modifiedat = now()
		WHERE id = $1 AND (title, sorttitle, year, description, rating) IS DISTINCT FROM
			(COALESCE($2::text, title), COALESCE($3::text, sorttitle), COALESCE($4::int, year),
			 COALESCE($5::text, description), COALESCE($6::numeric(3,1), rating))`,
		itemID, title, sort, year, description, rating); err != nil {
		return err
	}
	if len(gave.Genres) == 0 || hand[details.Genres] {
		return nil
	}
	have, err := genreNamesOf(ctx, tx, itemID)
	if err != nil || sameNames(have, gave.Genres) {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_itemgenres WHERE item_id = $1`, itemID); err != nil {
		return err
	}
	for _, name := range gave.Genres {
		if err := addGenreIn(ctx, tx, itemID, name); err != nil {
			return err
		}
	}
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = now() WHERE id = $1`, itemID)
	return err
}

// nameAgain gives the item, in tx, the title, the sort title and the year it is
// called apart from the files, where it still has a file's and no file gives
// one any more, and says whether it did so for the title and the year. A value
// something else gave the title since stays.
func nameAgain(ctx context.Context, tx pgx.Tx, itemID string, gave details.Gave, hand map[string]bool) ([]string, error) {
	var back []string
	if gave.Title == "" && !hand[details.Title] {
		ct, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items i SET title = b.title, modifiedat = now()
			FROM `+beforeFilesTable+` b WHERE i.id = $1 AND b.item_id = i.id AND i.title = b.filetitle`, itemID)
		if err != nil {
			return nil, err
		}
		if ct.RowsAffected() > 0 {
			back = append(back, details.Title)
		}
	}
	// The sort title of its own account: a file's that stayed beside a title
	// typed by hand would find a show by the file's name.
	if gave.Title == "" && !hand[HandSortTitle] {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items i SET sorttitle = b.sorttitle, modifiedat = now()
			FROM `+beforeFilesTable+` b WHERE i.id = $1 AND b.item_id = i.id AND i.sorttitle = b.filesorttitle`, itemID); err != nil {
			return nil, err
		}
	}
	if gave.Year == nil && !hand[details.Year] {
		ct, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items i SET year = b.year, modifiedat = now()
			FROM `+beforeFilesTable+` b WHERE i.id = $1 AND b.item_id = i.id AND i.year = b.fileyear`, itemID)
		if err != nil {
			return nil, err
		}
		if ct.RowsAffected() > 0 {
			back = append(back, details.Year)
		}
	}
	if gave.Title == "" && gave.Year == nil {
		if _, err := tx.Exec(ctx, `DELETE FROM `+beforeFilesTable+` WHERE item_id = $1`, itemID); err != nil {
			return nil, err
		}
	}
	return back, nil
}

// SearchNameSQL reads, on a catalog with migration 071, the name and year
// enrichment searches the reference database by, of the items aliased i: where
// the title or the year an item holds is one a details file gave it, the one it
// is called apart from the files. A file cannot say which film or show a title
// is, and so not what age it is for, until an id in it settles the match
// (change L.C11).
func SearchNameSQL() (join, title, year string) {
	return beforeFilesJoin,
		`CASE WHEN i.title = bf.filetitle THEN bf.title ELSE i.title END`,
		`CASE WHEN i.year = bf.fileyear THEN bf.year ELSE i.year END`
}

const beforeFilesJoin = `LEFT JOIN ` + beforeFilesTable + ` bf ON bf.item_id = i.id`

// SeriesNameSQL says, on a catalog with migration 071, what finds the series
// aliased i by the name $1 of a show's folder beside its scan title: its sort
// title, unless a file gave it that one, and the name it is called apart from
// the files (the reference database's of its match, else the one before the
// first file). A tvshow.nfo so neither makes two shows one nor one show two.
// year is the series' year apart from the files.
func SeriesNameSQL() (join, named, year string) {
	_, _, year = SearchNameSQL()
	return beforeFilesJoin,
		`(bf.sorttitle = $1 OR (i.sorttitle = $1 AND (i.sorttitle IS DISTINCT FROM bf.filesorttitle
			OR EXISTS (SELECT 1 FROM ` + handFieldsTable + ` h WHERE h.item_id = i.id AND h.field = '` + HandSortTitle + `'))))`,
		year
}

// FileName is what of an item's title and year a details file gave it and it
// still holds: nil where the item holds its own.
type FileName struct {
	// Title and Year are what the item holds.
	Title string
	Year  *int
	// FileTitle and FileYear are the file's, where the item holds them.
	FileTitle *string
	FileYear  *int
}

// FileNameOf is what a details file named and dated the item, on a catalog with
// migration 071; the zero value for an item no file did.
func (s *Store) FileNameOf(ctx context.Context, q Querier, itemID string) (FileName, error) {
	var n FileName
	err := q.QueryRow(ctx, `SELECT i.title, i.year,
			CASE WHEN i.title = bf.filetitle THEN bf.filetitle END, CASE WHEN i.year = bf.fileyear THEN bf.fileyear END
		FROM com_nalet_katalog_items i JOIN `+beforeFilesTable+` bf ON bf.item_id = i.id WHERE i.id = $1`, itemID).
		Scan(&n.Title, &n.Year, &n.FileTitle, &n.FileYear)
	if errors.Is(err, pgx.ErrNoRows) {
		return FileName{}, nil
	}
	return n, err
}

// KeepMatchName keeps, through q, the name and year of a series' match as what
// it is called apart from its files, also where the series keeps a file's or an
// admin's title: a folder of that name finds it (SeriesNameSQL). Nothing is
// kept of a locked title, nor of another type than series.
func KeepMatchName(ctx context.Context, q Querier, itemID, title, sortTitle string, year *int) error {
	_, err := q.Exec(ctx, `INSERT INTO `+beforeFilesTable+` (item_id, title, sorttitle, year)
		SELECT id, $2::text, $3::text, COALESCE($4::int, year) FROM com_nalet_katalog_items
		WHERE id = $1 AND type = 'series' AND NOT COALESCE(metadatalocked, false)
		ON CONFLICT (item_id) DO UPDATE SET title = excluded.title, sorttitle = excluded.sorttitle,
			year = COALESCE($4::int, `+beforeFilesTable+`.year)`, itemID, title, sortTitle, year)
	return err
}

// GenresGone reports whether the item's genres were a details file's that gives
// them no more, so that its match's are to replace them.
func (s *Store) GenresGone(ctx context.Context, q Querier, itemID string) (bool, error) {
	var gone bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+genresGoneTable+` WHERE item_id = $1)`, itemID).Scan(&gone)
	return gone, err
}

// ForgetGenresGone removes GenresGone's note of the item, once its genres are
// no longer the file's.
func (s *Store) ForgetGenresGone(ctx context.Context, q Querier, itemID string) error {
	return forgetGenresGone(ctx, q, itemID)
}

func forgetGenresGone(ctx context.Context, q querier, itemID string) error {
	_, err := q.Exec(ctx, `DELETE FROM `+genresGoneTable+` WHERE item_id = $1`, itemID)
	return err
}

func genreNamesOf(ctx context.Context, q querier, itemID string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT g.name FROM com_nalet_katalog_itemgenres x
		JOIN com_nalet_katalog_genres g ON g.id = x.genre_id WHERE x.item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// sameNames reports whether a and b name the same, whatever the order and how
// often.
func sameNames(a, b []string) bool {
	set := func(names []string) []string {
		out := slices.Clone(names)
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(set(a), set(b))
}

// addGenreIn gives the item the genre of the name, found or made.
func addGenreIn(ctx context.Context, tx pgx.Tx, itemID, name string) error {
	var genreID string
	err := tx.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_genres WHERE name = $1 ORDER BY id LIMIT 1`, name).Scan(&genreID)
	if errors.Is(err, pgx.ErrNoRows) {
		err = tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_genres (id, name)
			VALUES (gen_random_uuid()::varchar, $1) RETURNING id`, name).Scan(&genreID)
	}
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		VALUES (gen_random_uuid()::varchar, $1, $2)`, itemID, genreID)
	return err
}

// HandFieldsOf are the fields of the item an admin set by hand.
func (s *Store) HandFieldsOf(ctx context.Context, q Querier, itemID string) (map[string]bool, error) {
	return handFieldsOf(ctx, q, itemID)
}

func handFieldsOf(ctx context.Context, q querier, itemID string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `SELECT field FROM `+handFieldsTable+` WHERE item_id = $1`, itemID)
	if err != nil {
		return nil, err
	}
	fields, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, f := range fields {
		out[f] = true
	}
	return out, nil
}

// AnyHandFields reports whether an admin set a field of one of the items by
// hand; on a catalog without migration 071 nothing says so.
func AnyHandFields(ctx context.Context, q Querier, itemIDs ...string) (is bool, err error) {
	if ready, err := sidecarFilesReady(ctx, q); err != nil || !ready || len(itemIDs) == 0 {
		return false, err
	}
	err = q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+handFieldsTable+` WHERE item_id = ANY($1))`, itemIDs).Scan(&is)
	return is, err
}

// setHandFields records, in tx, that an admin set the fields of the item.
func setHandFields(ctx context.Context, tx pgx.Tx, itemID string, fields []string) error {
	for _, f := range fields {
		if _, err := tx.Exec(ctx, `INSERT INTO `+handFieldsTable+` (item_id, field) VALUES ($1, $2)
			ON CONFLICT DO NOTHING`, itemID, f); err != nil {
			return err
		}
	}
	return nil
}

// ReadSidecarsAgain has the item's files beside it read again at the next scan
// that meets them, whether they changed or not.
func (s *Store) ReadSidecarsAgain(ctx context.Context, q Querier, itemID string) error {
	_, err := q.Exec(ctx, `UPDATE `+sidecarFilesTable+` SET modifiedat = NULL WHERE item_id = $1 AND modifiedat IS NOT NULL`, itemID)
	return err
}

// deleteSidecarsOf removes, in tx, what is kept of the items' files beside them,
// of the fields set by hand, of their names apart from the files and of genres
// gone, on a catalog that has the tables (071).
func deleteSidecarsOf(ctx context.Context, tx pgx.Tx, ids []string) error {
	ready, err := sidecarFilesReady(ctx, tx)
	if err != nil || !ready {
		return err
	}
	for _, t := range []string{sidecarFilesTable, handFieldsTable, beforeFilesTable, genresGoneTable} {
		if _, err := tx.Exec(ctx, `DELETE FROM `+t+` WHERE item_id = ANY($1)`, ids); err != nil {
			return err
		}
	}
	return nil
}
