package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/chapters"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/storage"
)

// settings reads the library's settings (library.ReadSettings); handlers
// without a store have the defaults, the legacy layout.
func (h *Handlers) settings(ctx context.Context) (library.Settings, error) {
	if h.d.Store == nil {
		return library.Defaults(), nil
	}
	return library.ReadSettings(ctx, h.d.Store.Pool())
}

// folders are the folders the libraries have besides the default folder.
func (h *Handlers) folders(ctx context.Context) ([]library.Folder, error) {
	if h.d.Store == nil {
		return nil, nil
	}
	return library.AddedFolders(ctx, h.d.Store.Pool(), h.d.Cfg)
}

// paths are where the configuration puts the library.
func (h *Handlers) paths() library.Paths { return library.PathsOf(h.d.Cfg) }

// recordContract is the version of the library's contract a worker record's
// library key follows (platform-library/1).
const recordContract = 1

// itemLibrary is the library key of an item's worker record, with the
// setting library.layout=v2: where the item's records go and what the run
// works on. The workers compute no library path themselves.
type itemLibrary struct {
	Contract int            `json:"contract"`
	Root     string         `json:"root"`
	Storage  *recordStorage `json:"storage,omitempty"`
	ItemDir  *string        `json:"itemDir"`
	Blocked  *string        `json:"blocked"` // why the item cannot be recorded; the packager fails its step with it
	Source   *recordSource  `json:"source"`
	InboxDir string         `json:"inboxDir"`
	Build    *recordBuild   `json:"build"`
	Current  *recordVersion `json:"current"`
}

// recordStorage is the storage the title's folders are on, of several: its top,
// and what the mark there has to say (storage.Mark) before a worker writes
// anything. With one storage a record names none.
type recordStorage struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Root     string `json:"root"`
}

func recordStorageOf(p library.Paths) *recordStorage {
	set := p.Set()
	d := set.Holding(p.Root)
	if !set.Several() || d == nil {
		return nil
	}
	return &recordStorage{ID: d.ID, Name: d.Name, Platform: set.Platform(), Root: d.Root}
}

// recordSource is the original the run works on: the item's source behind
// its primary asset. Covers are the episodes the file holds when it holds
// several (library.CoversOf): the item first, then each episode it covers
// besides it, in episode order, which the source record's covers lists; left
// out for a file of one, whose record lists none.
type recordSource struct {
	SourceID    string   `json:"sourceId"`
	Recorded    bool     `json:"recorded"` // sources/<id>/ is written
	RecordDir   *string  `json:"recordDir"`
	LibraryPath *string  `json:"libraryPath"`
	SizeBytes   int64    `json:"sizeBytes"`
	QH1         *string  `json:"qh1"`
	Covers      []string `json:"covers,omitempty"`
}

// recordBuild is the version the run builds, and the marks it carries: what
// the run does (mode: establish, takein, add or repackage, library.RunOf),
// and the name the original gets in the version's folder when the run
// renames it in (establish, takein; null for add and repackage, whose
// original is in a version's folder already, or stays where it arrived).
// For add, versionDir is the folder taken in that holds the original, which
// the package is added to.
type recordBuild struct {
	VersionID    string          `json:"versionId"`
	StagingDir   string          `json:"stagingDir"`
	VersionDir   string          `json:"versionDir"`
	Mode         string          `json:"mode"`
	OriginalName *string         `json:"originalName"`
	CreatedBy    string          `json:"createdBy"`
	Chapters     []recordChapter `json:"chapters"`
	ChaptersFrom *string         `json:"chaptersFrom"`
	Segments     []recordSegment `json:"segments"`
}

type recordChapter struct {
	StartMs int64   `json:"startMs"`
	EndMs   int64   `json:"endMs"`
	Title   *string `json:"title"`
}

type recordSegment struct {
	Kind       string   `json:"kind"`
	StartMs    int64    `json:"startMs"`
	EndMs      int64    `json:"endMs"`
	Detector   *string  `json:"detector"`
	Confidence *float64 `json:"confidence"`
	Label      *string  `json:"label"`
}

// recordVersion is the version that plays.
type recordVersion struct {
	VersionID string `json:"versionId"`
	Dir       string `json:"dir"`
}

// recordSegmentKinds are the kinds of a version's detected range; any other is
// other, labelled with the catalog's kind (lower-case), as the library's
// record logic writes it.
var recordSegmentKinds = map[string]bool{"intro": true, "recap": true, "credits": true, "preview": true, "commercial": true,
	"other": true}

// itemLibraryOf is the library key of the item's worker record: the item is
// recorded first when it is not (its folder gets item.json); the source behind
// its primary asset is made when it has none (a title from before 040); the
// version the run builds is the one the pipeline builds for the item, made
// when there is none, or, when the source's version holds its original
// alone (taken), that one, which the run adds its package to. The run's mode
// is the source's (library.RunOf): it takes the title in while its step
// takein waits or runs. An item that cannot be recorded says why in blocked.
//
// It is made with the item's lock held, in one transaction: a removal of the
// item has it while its files go, and the item it removed is
// library.ErrNoItem here, so that no worker gets a folder to work in, or to
// move the original into, of a title that is gone.
func (h *Handlers) itemLibraryOf(ctx context.Context, itemID string) (*itemLibrary, error) {
	var lib *itemLibrary
	err := h.withItem(ctx, itemID, func(tx pgx.Tx) (err error) {
		lib, err = h.itemLibraryIn(ctx, tx, itemID)
		return err
	})
	return lib, err
}

// withItem runs do in a transaction that holds the lock of the item itemID;
// do reads the item again (EnsureItemRecord), which may be gone by then.
func (h *Handlers) withItem(ctx context.Context, itemID string, do func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, h.d.Store.Pool(), func(tx pgx.Tx) error {
		if err := library.LockItem(ctx, tx, itemID); err != nil {
			return err
		}
		return do(tx)
	})
}

// itemLibraryIn is itemLibraryOf in tx, which holds the item's lock.
func (h *Handlers) itemLibraryIn(ctx context.Context, tx pgx.Tx, itemID string) (*itemLibrary, error) {
	p, err := h.paths().OfTitle(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	lib := &itemLibrary{Contract: recordContract, Root: p.Root, Storage: recordStorageOf(p), InboxDir: p.InboxDir(itemID)}
	block := func(why string) {
		if lib.Blocked == nil {
			lib.Blocked = &why
		}
	}
	dir, err := p.EnsureItemRecord(ctx, tx, itemID)
	var blocked *library.Blocked
	switch {
	case errors.As(err, &blocked):
		block(blocked.Reason)
	case err != nil:
		return nil, err
	}
	if dir != "" {
		lib.ItemDir = &dir
	}
	src, err := p.EnsureSource(ctx, tx, itemID)
	if library.StorageAway(err) != nil {
		return nil, err
	}
	if err != nil {
		log.Printf("the worker record of %s: %v", itemID, err)
		block(err.Error())
	}
	var sourceIDs []string
	if src != nil {
		sourceIDs = []string{src.ID}
		lib.Source = &recordSource{SourceID: src.ID, Recorded: src.RecordedAt != nil, LibraryPath: src.LibraryPath,
			SizeBytes: src.SizeBytes, QH1: src.QH1}
		if dir != "" {
			rd := library.SourceDir(dir, src.ID)
			lib.Source.RecordDir = &rd
		}
		if lib.Source.Covers, err = library.CoversOf(ctx, tx, itemID); err != nil {
			return nil, err
		}
	}
	cur, err := library.Current(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	if cur != nil && cur.Dir != nil {
		lib.Current = &recordVersion{VersionID: cur.ID, Dir: *cur.Dir}
	}
	if dir == "" {
		return lib, nil
	}
	mode, taken := library.ModeEstablish, (*library.Version)(nil)
	if src != nil {
		takeIn, err := takingIn(ctx, tx, itemID)
		if err != nil {
			return nil, err
		}
		if mode, taken, err = library.RunOf(ctx, tx, src, takeIn); err != nil {
			return nil, err
		}
	}
	var b *recordBuild
	if taken != nil {
		vdir := library.VersionDir(dir, taken.ID)
		if taken.Dir != nil {
			vdir = filepath.Clean(*taken.Dir)
		}
		b = &recordBuild{VersionID: taken.ID, StagingDir: p.StagingDir(taken.ID), VersionDir: vdir}
	} else {
		var placed *errPlacedElsewhere
		if err := placedFor(ctx, tx, itemID, dir, sourceIDs); errors.As(err, &placed) {
			block(placed.Error())
			return lib, nil
		} else if err != nil {
			return nil, err
		}
		v, err := library.EnsureBuilding(ctx, tx, itemID, sourceIDs)
		if err != nil {
			return nil, err
		}
		b = &recordBuild{VersionID: v.ID, StagingDir: p.StagingDir(v.ID), VersionDir: library.VersionDir(dir, v.ID)}
		if src != nil && (mode == library.ModeEstablish || mode == library.ModeTakeIn) {
			name := library.OriginalName(arrivalName(src), 0)
			b.OriginalName = &name
		}
	}
	b.Mode, b.CreatedBy, b.Chapters, b.Segments = mode, "katalog-manager", []recordChapter{}, []recordSegment{}
	// The catalog's chapters go with a version of the original they are of
	// alone: one of another original - a title given another file - carries
	// the chapters its file holds, which the packager reads of it.
	ours := true
	if src != nil {
		if ours, err = chapters.OfSource(ctx, tx, itemID, src.ID); err != nil {
			return nil, err
		}
		if !ours {
			log.Printf("the worker record of %s: the catalog's chapters are of another original than %s: version %s carries "+
				"those of its file", itemID, src.ID, b.VersionID)
		}
	}
	rows, err := tx.Query(ctx, `SELECT startms, COALESCE(NULLIF(endms, 0), startms), title FROM com_nalet_katalog_itemchapters
		WHERE item_id = $1 AND $2::boolean ORDER BY COALESCE(ordinal, 0), startms, id`, itemID, ours)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var c recordChapter
		if err := rows.Scan(&c.StartMs, &c.EndMs, &c.Title); err != nil {
			rows.Close()
			return nil, err
		}
		c.Title = oneLine(c.Title)
		b.Chapters = append(b.Chapters, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(b.Chapters) > 0 {
		from := "original-file"
		b.ChaptersFrom = &from
	}
	rows, err = tx.Query(ctx, `SELECT kind, startms, COALESCE(NULLIF(endms, 0), startms), source, confidence::float8, label
		FROM com_nalet_katalog_mediasegments WHERE item_id = $1 ORDER BY startms, id`, itemID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var sg recordSegment
		var source *string
		if err := rows.Scan(&sg.Kind, &sg.StartMs, &sg.EndMs, &source, &sg.Confidence, &sg.Label); err != nil {
			return nil, err
		}
		sg.Detector, sg.Label = oneLine(source), oneLine(sg.Label)
		if kind := strings.ToLower(sg.Kind); recordSegmentKinds[kind] {
			sg.Kind = kind
		} else {
			sg.Kind, sg.Label = "other", &kind
		}
		b.Segments = append(b.Segments, sg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lib.Build = b
	return lib, nil
}

// whereTheOriginalLies is where the original the catalog has at path (the
// asset of the title's file) lies: path, while a file is there; else the
// place in a version's folder of the title that the catalog has not
// recorded where a run left it (it renamed the original there, and its
// handover was not taken: library.UnrecordedOriginal), which a worker is
// handed instead, so none is sent to a place where nothing is; path when it
// is in neither.
func (h *Handlers) whereTheOriginalLies(ctx context.Context, itemID, path string) string {
	if _, err := storage.Lstat(path); err == nil || path == "" {
		return path
	}
	pool := h.d.Store.Pool()
	pl, err := library.PlaceOf(ctx, pool, itemID)
	if err != nil {
		return path
	}
	src, err := library.SourceAt(ctx, pool, filepath.Clean(path))
	if err != nil || src == nil {
		return path
	}
	found, err := library.UnrecordedOriginal(ctx, pool, h.paths().ItemDir(pl), src)
	if err != nil {
		log.Printf("the original of %s, gone from %s: %v", itemID, path, err)
		return path
	}
	if found == "" {
		return path
	}
	log.Printf("the original of %s is not at %s, where the catalog has it, and lies at %s, where a run left it: "+
		"its handover is not recorded yet", itemID, path, found)
	return found
}

// errPlacedElsewhere says the version the pipeline builds for the item is
// in the record for another source: a run placed it, and its handover was
// not taken.
type errPlacedElsewhere struct{ versionID string }

func (e *errPlacedElsewhere) Error() string {
	return fmt.Sprintf("version %s is in the library for another file of the title, and its handover is not recorded: "+
		"retry its package step, which reports it again, before the title's new file is packaged", e.versionID)
}

// placedFor refuses, with the v2 layout, to make the version being built of
// the item, whose folder in the item folder dir is in the record, a version
// of other sources than its own: a run placed it, its handover was lost,
// and the run taken again reports it as it is (it must find it the same).
func placedFor(ctx context.Context, q library.Querier, itemID, dir string, sourceIDs []string) error {
	v, err := library.Building(ctx, q, itemID)
	if err != nil || v == nil || len(sourceIDs) == 0 || slices.Equal(v.SourceIDs, sourceIDs) {
		return err
	}
	if placed, err := library.Placed(dir, v.ID); err != nil || !placed {
		return err
	}
	return &errPlacedElsewhere{versionID: v.ID}
}

// takingIn reports whether the item is being taken in: its step takein waits
// for the packager, or runs.
func takingIn(ctx context.Context, q library.Querier, itemID string) (bool, error) {
	var ok bool
	err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 AND step = 'takein' AND status IN ('pending', 'in_progress'))`, itemID).Scan(&ok)
	return ok, err
}

// arrivalName is the name the source's original arrived with, whose
// extension its name in the library keeps: its file's where it lies, else
// the one the catalog keeps.
func arrivalName(s *library.Source) string {
	if s.ArrivalPath != nil && *s.ArrivalPath != "" {
		return filepath.Base(*s.ArrivalPath)
	}
	return s.Filename
}

// sidecarCopies are, for an original that lies in its version's folder, the
// copies its source's record keeps of the subtitle files that came with it
// (sources/<sourceId>/<name>), by the content its source.json lists of each:
// the files the catalog's rows point at whose bytes a copy holds are the
// original's subtitle files (their rows point at them where they arrived
// until it is retired), wherever they lie, so no name they arrived under is
// needed to find them. The record is read for the first file asked for (read),
// and not for a title that has none.
type sidecarCopies struct {
	itemDir, sourceID string
	byHash            map[string][]string // a copy's sha256 (hex): the copies of it, relative to the item's folder; nil before the record is read
}

// of is the copy the record keeps of the subtitle file at path, each copy
// for one file; "" when the record keeps no copy of it. An error says that the
// file could not be read or, as an outOfReach, that the record could not.
func (c *sidecarCopies) of(path string) (string, error) {
	digest, _, err := library.SHA256File(path)
	if err != nil {
		return "", err
	}
	if c.byHash == nil {
		if c.byHash, err = c.read(); err != nil {
			return "", err
		}
	}
	files := c.byHash[digest]
	if len(files) == 0 {
		return "", nil
	}
	c.byHash[digest] = files[1:]
	return filepath.Join(c.itemDir, filepath.FromSlash(files[0])), nil
}

// sidecarCopiesOf are the sidecar copies of the item's original at source
// when it lies in its version's folder; nil when it does not (the files
// beside it are its subtitle files), or when the item has no folder.
func (h *Handlers) sidecarCopiesOf(ctx context.Context, itemID, source string) (*sidecarCopies, error) {
	pool := h.d.Store.Pool()
	pl, err := library.PlaceOf(ctx, pool, itemID)
	var unplaced *library.Unplaced
	switch {
	case errors.As(err, &unplaced) || errors.Is(err, library.ErrNoItem):
		return nil, nil
	case err != nil:
		return nil, err
	}
	itemDir := h.paths().ItemDir(pl)
	if _, ok := library.VersionFolderOf(itemDir, source); !ok {
		return nil, nil
	}
	src, err := library.SourceAt(ctx, pool, filepath.Clean(source))
	if err != nil || src == nil {
		return nil, err
	}
	return &sidecarCopies{itemDir: itemDir, sourceID: src.ID}, nil
}

// read reads byHash in the source's record. A source without a record keeps no
// copies; a record that cannot be read is an outOfReach.
func (c *sidecarCopies) read() (map[string][]string, error) {
	byHash := map[string][]string{}
	record := filepath.Join(library.SourceDir(c.itemDir, c.sourceID), "source.json")
	b, err := storage.ReadFile(record)
	if library.NotThere(err) {
		return byHash, nil // no record: no copies
	}
	if err != nil {
		return nil, &outOfReach{record, err}
	}
	var rec struct {
		Sidecars []struct {
			File   string `json:"file"`
			Kind   string `json:"kind"`
			SHA256 string `json:"sha256"`
		} `json:"sidecars"`
	}
	if json.Unmarshal(b, &rec) != nil {
		return byHash, nil
	}
	prefix := "sources/" + c.sourceID + "/"
	for _, s := range rec.Sidecars {
		if s.Kind != "subtitle" || !strings.HasPrefix(s.File, prefix) || strings.Contains(s.File, "..") {
			continue
		}
		digest := strings.TrimPrefix(s.SHA256, "sha256:")
		byHash[digest] = append(byHash[digest], s.File)
	}
	return byHash, nil
}

// oneLine is a record's one-line text, nil when there is none.
func oneLine(s *string) *string {
	if s == nil {
		return nil
	}
	v := strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(*s))
	if v == "" {
		return nil
	}
	return &v
}

// extraLibrary is the library key of an extra's worker record, with the
// setting library.layout=v2: where its folder goes in its title's, where the
// transcoder hands it to the packager and where the packager stages it, what
// its extra.json records, and the original it is packaged from.
type extraLibrary struct {
	Contract   int            `json:"contract"`
	Storage    *recordStorage `json:"storage,omitempty"`
	ItemDir    *string        `json:"itemDir"`
	InboxDir   string         `json:"inboxDir"`
	StagingDir string         `json:"stagingDir"`
	ExtraDir   *string        `json:"extraDir"`
	Recorded   bool           `json:"recorded"`
	Record     extraRecordOf  `json:"record"`
	Original   *extraOriginal `json:"original"`
}

// extraRecordOf is what the extra's extra.json records of it.
type extraRecordOf struct {
	Kind            string          `json:"kind"`
	Title           string          `json:"title"`
	LocalizedTitles json.RawMessage `json:"localizedTitles"`
	Language        *string         `json:"language"`
	SeasonNumber    *int32          `json:"seasonNumber"`
	Origin          json.RawMessage `json:"origin"`
	CreatedAt       string          `json:"createdAt"`
	CreatedBy       string          `json:"createdBy"`
}

// extraOriginal is the file the extra is packaged from.
type extraOriginal struct {
	Name      string  `json:"name"`
	SizeBytes *int64  `json:"sizeBytes"`
	QH1       *string `json:"qh1"`
}

// extraLibraryOf is the library key of the extra id's worker record, its
// title recorded first when it is not; library.ErrNoItem when it went with its
// title meanwhile (as itemLibraryOf).
func (h *Handlers) extraLibraryOf(ctx context.Context, id, itemID string) (*extraLibrary, error) {
	var lib *extraLibrary
	err := h.withItem(ctx, itemID, func(tx pgx.Tx) (err error) {
		lib, err = h.extraLibraryIn(ctx, tx, id, itemID)
		return err
	})
	return lib, err
}

// extraLibraryIn is extraLibraryOf in tx, which holds the title's lock.
func (h *Handlers) extraLibraryIn(ctx context.Context, tx pgx.Tx, id, itemID string) (*extraLibrary, error) {
	p, err := h.paths().OfTitle(ctx, tx, itemID)
	if err != nil {
		return nil, err
	}
	lib := &extraLibrary{Contract: recordContract, Storage: recordStorageOf(p), InboxDir: p.ExtraInboxDir(id),
		StagingDir: p.ExtraStagingDir(id)}
	dir, err := p.EnsureItemRecord(ctx, tx, itemID)
	var blocked *library.Blocked
	if errors.As(err, &blocked) {
		log.Printf("the worker record of extra %s: its title %s cannot be recorded: %s", id, itemID, blocked.Reason)
		dir = ""
	} else if err != nil {
		return nil, err
	}
	if dir != "" {
		x := library.ExtraDir(dir, id)
		lib.ItemDir, lib.ExtraDir = &dir, &x
	}
	var localized, origin []byte
	var createdAt time.Time
	var registeredBy string
	var sourcePath *string
	var size *int64
	var qh1 *string
	if err := tx.QueryRow(ctx, `SELECT kind, title, localizedtitles, language, seasonnumber, origin, createdat, registeredby,
			recordedat IS NOT NULL, sourcepath, sourcesize, sourceqh1
		FROM com_nalet_katalog_itemextras WHERE id = $1`, id).Scan(&lib.Record.Kind, &lib.Record.Title, &localized,
		&lib.Record.Language, &lib.Record.SeasonNumber, &origin, &createdAt, &registeredBy, &lib.Recorded, &sourcePath,
		&size, &qh1); err != nil {
		return nil, fmt.Errorf("the extra %s: %w", id, err)
	}
	lib.Record.LocalizedTitles = json.RawMessage("{}")
	if len(localized) > 0 {
		lib.Record.LocalizedTitles = localized
	}
	lib.Record.Origin = json.RawMessage("null")
	if len(origin) > 0 {
		lib.Record.Origin = origin
	}
	lib.Record.CreatedAt = library.Timestamp(createdAt)
	lib.Record.CreatedBy = "katalog-manager/" + registeredBy
	if sourcePath != nil {
		lib.Original = &extraOriginal{Name: filepath.Base(*sourcePath), SizeBytes: size, QH1: qh1}
	}
	return lib, nil
}

// mintVersion makes, with the v2 layout, the version the package's run of the
// item builds, of the source behind its primary asset: when its transcode is
// done and its package is next. A source whose version holds its original
// alone (taken) gets none: the run adds its package to that one. Best-effort,
// as the promotion: the worker record makes it when it is missing.
func (h *Handlers) mintVersion(ctx context.Context, itemID string) {
	set, err := h.settings(ctx)
	if err != nil || !set.V2() {
		return
	}
	pool := h.d.Store.Pool()
	src, err := h.paths().EnsureSource(ctx, pool, itemID)
	if err != nil || src == nil {
		if err != nil {
			log.Printf("putStep: the source of %s: %v", itemID, err)
		}
		return
	}
	if taken, err := library.TakenOf(ctx, pool, src); err != nil || taken != nil {
		if err != nil {
			log.Printf("putStep: the versions of %s: %v", itemID, err)
		}
		return
	}
	if pl, err := library.PlaceOf(ctx, pool, itemID); err == nil {
		if err := placedFor(ctx, pool, itemID, h.paths().ItemDir(pl), []string{src.ID}); err != nil {
			log.Printf("putStep: the version of %s: %v", itemID, err)
			return
		}
	}
	if _, err := library.EnsureBuilding(ctx, pool, itemID, []string{src.ID}); err != nil {
		log.Printf("putStep: the version of %s: %v", itemID, err)
	}
}
