package rest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/chapters"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/sourceprobe"
	"github.com/zaentrum/katalog-manager/internal/sourcetracks"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// The v2 packaging-complete (platform-library/1, 2.5 and 2.6): the packager
// built a version (an extra's folder) in staging and renamed it into the
// record; the catalog takes it once what it says holds, reading the small
// files of its chain only, and the run is done when it answers 2xx. A version
// it refuses is moved out of the record, so the next run renames a whole one
// into its place.

// refused is a v2 packaging-complete the catalog does not take: a stale run
// (409) or a chain that does not hold (422), saying why.
type refused struct {
	status int
	reason string
}

func (e *refused) Error() string { return e.reason }

func stale(format string, args ...any) error {
	return &refused{status: http.StatusConflict, reason: fmt.Sprintf(format, args...)}
}

func brokenChain(format string, args ...any) error {
	return &refused{status: http.StatusUnprocessableEntity, reason: fmt.Sprintf(format, args...)}
}

// v2Payload is what the packager sends for a version (2.5) or an extra (2.6).
// A run that renamed the original into the version's folder (establish,
// takein) names it there (original); a version taken in (takenIn) has no
// package, and names no packageId nor complete.
type v2Payload struct {
	Layout         string          `json:"layout"`
	VersionID      string          `json:"versionId"`
	ExtraID        string          `json:"extraId"`
	PackageID      string          `json:"packageId"`
	VersionDir     string          `json:"versionDir"`
	ExtraDir       string          `json:"extraDir"`
	Complete       string          `json:"complete"`
	SourceID       string          `json:"sourceId"`
	SourceRecorded bool            `json:"sourceRecorded"`
	Package        json.RawMessage `json:"package"`
	Sidecars       []v2Sidecar     `json:"sidecars"`
	Source         map[string]any  `json:"source"`
	Original       *v2Original     `json:"original"`
	TakenIn        bool            `json:"takenIn"`
}

// v2Original is the original a run renamed into the version's folder: where
// it lies now, and its name there.
type v2Original struct {
	Path string `json:"path"`
	Name string `json:"name"`
}

// errNoTakeIn says a version cannot be taken in: the catalog lacks migration
// 044.
var errNoTakeIn = errors.New("migration 044 (db/migrations/044_library_takein.sql) is not applied: " +
	"no version is taken in until it is")

// v2Sidecar maps a subtitle file the scanner paired (its subtitle asset) to
// the rendition the packager made of it.
type v2Sidecar struct {
	SubtitleAssetID string `json:"subtitleAssetId"`
	Rendition       string `json:"rendition"`
	Path            string `json:"path"`
}

// isV2 reports whether a packaging-complete body is the v2 payload.
func isV2(body map[string]any) bool {
	l, _ := body["layout"].(string)
	return l == "v2"
}

// chainOf reads the small files of a package folder's chain and checks them
// against the payload: .complete is complete, the hash of package.json,
// whose packageId is the payload's. It answers package.json, decoded.
func chainOf(dir, complete, packageID string) (map[string]any, []byte, error) {
	marker, err := storage.ReadFile(filepath.Join(dir, library.CompleteFile))
	if err != nil {
		return nil, nil, brokenChain("%s: %v", filepath.Join(dir, library.CompleteFile), err)
	}
	body, err := storage.ReadFile(filepath.Join(dir, library.PackageFile))
	if err != nil {
		return nil, nil, brokenChain("%s: %v", filepath.Join(dir, library.PackageFile), err)
	}
	sum := sha256.Sum256(body)
	hash := "sha256:" + hex.EncodeToString(sum[:])
	switch {
	case strings.TrimSpace(string(marker)) != complete:
		return nil, nil, brokenChain(".complete holds %s, and the packager says %s", strings.TrimSpace(string(marker)), complete)
	case complete != hash:
		return nil, nil, brokenChain("package.json's hash is %s, and .complete says %s", hash, complete)
	}
	var pkg map[string]any
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if err := dec.Decode(&pkg); err != nil || pkg == nil {
		return nil, nil, brokenChain("package.json is no JSON object: %v", err)
	}
	if id := asString(pkg["packageId"]); id == nil || *id != packageID {
		return nil, nil, brokenChain("package.json's packageId is %v, and the packager says %s", deref(id), packageID)
	}
	return pkg, body, nil
}

func deref(s *string) string {
	if s == nil {
		return "none"
	}
	return *s
}

// readRecord reads a record of a package folder (version.json, extra.json).
func readRecord(path string) (map[string]any, error) {
	b, err := storage.ReadFile(path)
	if err != nil {
		return nil, brokenChain("%s: %v", path, err)
	}
	var doc map[string]any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, brokenChain("%s is no JSON object", path)
	}
	return doc, nil
}

// supersedeEventID is the id of the event that records the supersession of
// the version old by next: the same for the same two, so a call taken again
// finds the event it wrote.
func supersedeEventID(old, next string) string {
	return library.IDOf("package-superseded:" + old + ":" + next)
}

// packagingCompleteV2 serves the v2 payload of POST
// /api/items/{id}/packaging-complete (2.5). It takes the version when:
//   - versionId is the item's version being built, its version taken in
//     when the package is added to it, or its complete one (a report taken
//     again: the same answer);
//   - versionDir is VersionDir(the item, versionId);
//   - .complete holds complete, which is the hash of package.json, whose
//     packageId is packageId;
//   - version.json names versionId, and sourceId among its sources, whose
//     record (sources/<id>/checksums.sha256) is written;
//   - the original the run renamed into the version's folder, when it names
//     one, lies there under the name the library gives it, version.json's
//     originalFiles name it, and it is the source's (its size, its quick
//     hash).
//
// A version taken in (takenIn: true) has no package: what the version and
// its original are must hold as above, and the folder has no .complete; it
// is recorded taken, the title playing from its original.
//
// A stale run is 409, a chain that does not hold 422; the version's folder is
// then moved out of the record unless it is a version the catalog keeps, an
// original the run renamed into it first put back where the catalog says it
// lies; a version taken in keeps its folder, the package added to it going
// out. A version taken: the one it supersedes gets its package-superseded
// event first, then one transaction records the version complete (the other
// superseded), its source recorded (where its original lies now, when the
// run renamed it into the folder, and the asset of the title's file with
// it), the packaged asset of package.json, the package's subtitles, the
// source's tracks and probe, and the item modified, with the episodes its
// file covers besides it, whose projections play its version.
func (h *Handlers) packagingCompleteV2(w http.ResponseWriter, r *http.Request, itemID string, raw map[string]any) {
	ctx := reqCtx(r)
	var in v2Payload
	if b, err := json.Marshal(raw); err != nil || json.Unmarshal(b, &in) != nil {
		writeError(w, http.StatusBadRequest, "the body is no v2 payload")
		return
	}
	required := [][2]string{{"versionId", in.VersionID}, {"versionDir", in.VersionDir}, {"sourceId", in.SourceID}}
	if !in.TakenIn {
		required = append(required, [2]string{"packageId", in.PackageID}, [2]string{"complete", in.Complete})
	}
	for _, f := range required {
		if strings.TrimSpace(f[1]) == "" {
			writeError(w, http.StatusBadRequest, "the v2 payload names no "+f[0])
			return
		}
	}
	if in.TakenIn && (in.Original == nil || strings.TrimSpace(in.Original.Path) == "") {
		writeError(w, http.StatusBadRequest, "the v2 payload of a version taken in names no original")
		return
	}
	if h.inThisContainer(w, &in.VersionDir) || in.Original != nil && h.inThisContainer(w, &in.Original.Path) {
		return
	}
	began := time.Now()
	answer, err := h.takeVersion(ctx, itemID, in)
	err = h.unlessAway(ctx, itemID, began, err)
	if libraryAway(w, "packagingComplete: "+itemID+" version "+in.VersionID, err) {
		return
	}
	var no *refused
	switch {
	case errors.As(err, &no):
		named := ""
		if in.Original != nil {
			named = in.Original.Path
		}
		if moved := h.dropRefusedVersion(ctx, itemID, in.VersionID, named); moved != "" {
			no.reason += "; " + moved
		}
		log.Printf("packagingComplete: %s version %s refused: %s", itemID, in.VersionID, no.reason)
		writeError(w, no.status, no.reason)
		return
	case errors.Is(err, errNoTakeIn):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	case errors.Is(err, library.ErrNoItem):
		writeError(w, http.StatusNotFound, "unknown item: "+itemID)
		return
	case err != nil:
		log.Printf("packagingComplete: %s version %s: %v", itemID, in.VersionID, err)
		writeError(w, http.StatusInternalServerError, "the version could not be recorded: "+err.Error())
		return
	}
	// The title's package completed (or its original was taken in): the
	// library's compliance check looks at it again.
	h.touch(ctx, itemID)
	h.chaptersOfItsOriginal(ctx, itemID, in.SourceID)
	writeJSON(w, http.StatusOK, answer)
}

// chaptersOfItsOriginal has the catalog take the chapters of the title's
// version of the original sourceID from that original's record, written in
// the run that made it, while the catalog's chapters are of another original
// (a title given another file, chapters.OfSource): the title's chapters are
// its new file's from then on, as chapters.FromRecord settles a title, those
// it replaces kept to undo. A record that cannot say leaves the title to the
// chapters backfill, as one a read settled already is left as it is.
func (h *Handlers) chaptersOfItsOriginal(ctx context.Context, itemID, sourceID string) {
	pool := h.d.Store.Pool()
	if ready, err := h.d.Store.ChapterReadsReady(ctx); err != nil || !ready {
		return
	}
	ours, err := chapters.OfSource(ctx, pool, itemID, sourceID)
	if err != nil {
		log.Printf("packagingComplete: %s: whether the catalog's chapters are of original %s could not be read: %v", itemID, sourceID, err)
		return
	}
	if ours {
		return
	}
	rec := chapters.RecordOf(ctx, pool, h.paths(), itemID, sourceID)
	settled, err := chapters.FromRecord(ctx, h.d.Store, itemID, sourceID, rec, time.Now().UTC())
	switch {
	case err != nil:
		log.Printf("packagingComplete: %s: the chapters of original %s could not be taken from its record: %v", itemID, sourceID, err)
	case settled:
		log.Printf("packagingComplete: %s: the catalog's chapters are those of original %s's record now", itemID, sourceID)
	default:
		log.Printf("packagingComplete: %s: the record of original %s settles no chapters (%s): the chapters backfill reads them",
			itemID, sourceID, orWhy(rec))
	}
}

// orWhy says why a source record settles nothing.
func orWhy(rec chapters.RecordRead) string {
	switch {
	case rec.Err != nil:
		return rec.Err.Error()
	case rec.Held != "":
		return rec.Held
	case rec.Why != "":
		return rec.Why
	}
	return "a read of it settled the title already, or it waits for an admin"
}

// notMoved refuses what a worker built for the title pl once that lies on another
// storage: a run whose step was given up doesn't keep a title from moving, and its
// folder is on the old one.
func (h *Handlers) notMoved(ctx context.Context, q library.Querier, pl library.Place) error {
	moved, err := h.paths().Moved(ctx, q, pl)
	if err == nil && moved {
		return stale("the title moved to another storage meanwhile")
	}
	return err
}

// takeVersion validates and records the version of the payload in (see
// packagingCompleteV2), and answers what it did.
func (h *Handlers) takeVersion(ctx context.Context, itemID string, in v2Payload) (map[string]any, error) {
	pool := h.d.Store.Pool()
	p := h.paths()
	pl, err := library.PlaceOf(ctx, pool, itemID)
	var unplaced *library.Unplaced
	if errors.As(err, &unplaced) {
		return nil, stale("the item has no folder in the library: %s", unplaced.Reason)
	}
	if err != nil {
		return nil, err
	}
	p = p.Of(pl)
	itemDir := p.ItemDir(pl)
	v, err := library.VersionByID(ctx, pool, in.VersionID)
	if err != nil {
		return nil, err
	}
	switch {
	case v == nil || v.ItemID != itemID:
		return nil, stale("version %s is no version the item builds", in.VersionID)
	case v.State == library.VersionSuperseded || v.State == library.VersionRemoved:
		return nil, stale("version %s is %s: the run is stale", in.VersionID, v.State)
	}
	want := library.VersionDir(itemDir, in.VersionID)
	if filepath.Clean(in.VersionDir) != want {
		return nil, stale("versionDir is %s, and the version's folder is %s", in.VersionDir, want)
	}
	// A volume that is away holds none of what is read from here on, which
	// says nothing of the package.
	if err := p.Present(); err != nil {
		return nil, err
	}
	if in.TakenIn {
		return h.takeIn(ctx, pl, itemDir, want, v, in)
	}
	pkg, _, err := chainOf(want, in.Complete, in.PackageID)
	if err != nil {
		return nil, err
	}
	ver, sources, err := versionRecordOf(itemDir, want, in)
	if err != nil {
		return nil, err
	}
	if v.State == library.VersionComplete {
		return h.versionAnswer(ctx, pool, itemID, in.VersionID, pkg)
	}
	var orig *movedOriginal
	if in.Original != nil {
		if orig, err = h.movedOriginalOf(ctx, itemID, want, ver, in); err != nil {
			return nil, err
		}
	}

	// The version it supersedes gets its event first: the record comes first.
	prev, err := library.Current(ctx, pool, itemID)
	if err != nil {
		return nil, err
	}
	var ev *library.Event
	if prev != nil {
		ev = &library.Event{ID: supersedeEventID(prev.ID, in.VersionID), At: time.Now().UTC().Truncate(time.Second),
			By: "katalog-manager", Kind: library.EventPackageSuperseded, VersionID: prev.ID,
			Successor: &library.Successor{VersionID: in.VersionID, PackageID: in.PackageID}}
		if prev.PackageID != nil {
			ev.PackageID = *prev.PackageID
		}
		if found, err := library.FindEvent(itemDir, ev.ID, ev.Kind); err != nil {
			return nil, err
		} else if found != "" {
			if at, err := time.Parse("20060102T150405Z", filepath.Base(found)[:16]); err == nil {
				ev.At = at
			}
		}
		if _, err := library.WriteEvent(itemDir, *ev); err != nil {
			return nil, err
		}
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := library.LockItem(ctx, tx, itemID); err != nil {
		return nil, err
	}
	// the title's row before its package step, which completing the version locks
	if err := library.LockTitleRow(ctx, tx, itemID); err != nil {
		return nil, err
	}
	if err := h.notMoved(ctx, tx, pl); err != nil {
		return nil, err
	}
	cur, err := library.VersionByID(ctx, tx, in.VersionID)
	if err != nil {
		return nil, err
	}
	if cur == nil || (cur.State != library.VersionBuilding && cur.State != library.VersionTaken) {
		if cur != nil && cur.State == library.VersionComplete {
			return h.versionAnswer(ctx, tx, itemID, in.VersionID, pkg)
		}
		return nil, stale("version %s is no longer being built", in.VersionID)
	}
	if prev != nil {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET state = 'superseded', supersededby = $2,
				supersededat = $3, supersedeeventid = $4, modifiedat = now()
			WHERE id = $1 AND state = 'complete'`, prev.ID, in.VersionID, ev.At, ev.ID); err != nil {
			return nil, err
		}
	}
	completed := time.Now().UTC()
	if c := asString(pkg["createdAt"]); c != nil {
		if t, err := time.Parse(time.RFC3339, *c); err == nil {
			completed = t
		}
	}
	// What the version holds now; it turns complete last (below).
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET packageid = $2, dir = $3,
			completedat = $4, sourceids = $5, modifiedat = now()
		WHERE id = $1`, in.VersionID, in.PackageID, want, completed, sources); err != nil {
		return nil, err
	}
	sidecars, err := json.Marshal(in.Sidecars)
	if err != nil {
		return nil, err
	}
	if in.Sidecars == nil {
		sidecars = []byte("[]")
	}
	if err := h.recordTheSource(ctx, tx, itemID, itemDir, in.SourceID, sidecars, orig); err != nil {
		return nil, err
	}
	written, err := h.writePackaged(ctx, tx, itemID, itemDir, want, in.VersionID, pkg)
	if err != nil {
		return nil, err
	}
	if _, err := h.d.Store.RecordSourceTracksIn(ctx, tx, itemID,
		sourcetracks.FromManifest(tracksManifest(pkg, library.SourceDir(itemDir, in.SourceID)))); err != nil {
		return nil, err
	}
	if _, err := sourceprobe.Fill(ctx, tx, itemID, sourceFromManifest(in.Source)); err != nil {
		return nil, err
	}
	if d, ok := asLong(pkg["durationMs"]); ok && d > 0 {
		if err := sourceprobe.FillEmpty(ctx, tx, itemID, sourceprobe.Probe{DurationMs: &d}); err != nil {
			return nil, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET modifiedat = now() WHERE id = $1`, itemID); err != nil {
		return nil, err
	}
	// The episodes its file covers play this version now.
	if err := library.MarkCoveredChanged(ctx, tx, itemID); err != nil {
		return nil, err
	}
	// Its package is whole: no room is promised to it any more.
	if err := store.PlaceOver(ctx, tx, itemID, ""); err != nil {
		return nil, err
	}
	// The last write: it locks the title's package step, whose reports wait
	// from here to the commit.
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET state = 'complete' WHERE id = $1`, in.VersionID); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}

	ev2 := events.NewItemEvent(itemID)
	ev2.Type, ev2.Status, ev2.Source = pl.Type, "done", "katalog-manager"
	if h.d.Events.Enabled() {
		ev2.Identity = h.d.Store.EventIdentity(ctx, itemID)
	}
	h.d.Events.EmitItem(ctx, events.TopicPackaged, ev2)
	answer := map[string]any{"itemId": itemID, "versionId": in.VersionID, "current": true, "superseded": nil,
		"packagedAssetWritten": true, "subtitlesWritten": written, "audioTracks": len(asListOfMap(asMap(pkg["renditions"])["audio"]))}
	if prev != nil {
		answer["superseded"] = prev.ID
	}
	return answer, nil
}

// versionRecordOf reads the version.json of the version folder want, which
// must name the payload's version and its source among its sources, whose
// record must be written: it answers the record and its sources.
func versionRecordOf(itemDir, want string, in v2Payload) (map[string]any, []string, error) {
	ver, err := readRecord(filepath.Join(want, library.VersionFile))
	if err != nil {
		return nil, nil, err
	}
	if id := asString(ver["versionId"]); id == nil || *id != in.VersionID {
		return nil, nil, brokenChain("version.json names version %s, not %s", deref(id), in.VersionID)
	}
	sources := []string{}
	for _, s := range asList(ver["sourceIds"]) {
		if id := asString(s); id != nil {
			sources = append(sources, *id)
		}
	}
	if !contains(sources, in.SourceID) {
		return nil, nil, brokenChain("version.json's sources %v do not name source %s", sources, in.SourceID)
	}
	if _, err := storage.Stat(filepath.Join(library.SourceDir(itemDir, in.SourceID), library.SumsFile)); err != nil {
		return nil, nil, brokenChain("the source's record sources/%s is not written: %v", in.SourceID, err)
	}
	return ver, sources, nil
}

// movedOriginal is the original a run renamed into the version's folder:
// where it lies now and its name there, and where the catalog had it before.
type movedOriginal struct {
	path, name, from string
}

// movedOriginalOf checks the original the payload in names, which the run
// renamed into the version's folder want: it lies directly in the folder,
// under the name the library gives an original, version.json's
// originalFiles (ver's) name it, and it is the file of the payload's source,
// a source of the item still there, being retired or not (its size, and its
// quick hash when it was recorded with one).
func (h *Handlers) movedOriginalOf(ctx context.Context, itemID, want string, ver map[string]any, in v2Payload) (*movedOriginal, error) {
	o := in.Original
	path := filepath.Clean(o.Path)
	if !filepath.IsAbs(o.Path) || filepath.Dir(path) != want {
		return nil, brokenChain("the original's path %s does not lie in the version's folder %s", o.Path, want)
	}
	if o.Name != filepath.Base(path) || !library.IsOriginalName(o.Name) {
		return nil, brokenChain("the original's name %q is not the one the library gives it in its version's folder (%s)",
			o.Name, filepath.Base(path))
	}
	if files, ok := ver["originalFiles"]; ok {
		named := false
		for _, f := range asList(files) {
			if s := asString(f); s != nil && *s == o.Name {
				named = true
			}
		}
		if !named {
			return nil, brokenChain("version.json's originalFiles do not name the original %s", o.Name)
		}
	}
	src, err := library.SourceByID(ctx, h.d.Store.Pool(), in.SourceID)
	switch {
	case err != nil:
		return nil, err
	case src == nil || src.ItemID != itemID:
		return nil, stale("source %s is no source of the item", in.SourceID)
	case src.State == library.SourceRetiring:
		// not moved yet, as it lies here: its retirement goes by an older version,
		// and is called off once this one is recorded (library.Retirer)
	case src.State != library.SourcePresent:
		return nil, stale("source %s is %s: its original is no longer the title's", in.SourceID, src.State)
	}
	fi, err := storage.Stat(path)
	if err != nil {
		return nil, brokenChain("the original %s: %v", path, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, brokenChain("the original %s is no file", path)
	}
	if fi.Size() != src.SizeBytes {
		return nil, brokenChain("the original %s is %d bytes, and source %s was recorded with %d", path, fi.Size(), src.ID,
			src.SizeBytes)
	}
	if src.QH1 != nil {
		if _, qh1, err := library.QH1(path); err != nil {
			return nil, brokenChain("the original %s: %v", path, err)
		} else if qh1 != *src.QH1 {
			return nil, brokenChain("the original %s has the quick hash %s, and source %s was recorded with %s", path, qh1,
				src.ID, *src.QH1)
		}
	}
	return &movedOriginal{path: path, name: o.Name, from: deref(src.ArrivalPath)}, nil
}

// recordTheSource records, in tx, the source sourceID of the item: its record
// written (sources/<id>/), how the packager mapped its subtitle files, and,
// when the run renamed its original into the version's folder (orig), where
// it lies now, which the asset of the title's file follows. A source with a
// version keeps no name it arrived under: its name is the library's (its
// name in the version's folder, or the one its record gives it), and the
// place it had among the arrivals goes. The library folder it came from is
// kept first (KeepFolderOf): nothing else says it from then on.
func (h *Handlers) recordTheSource(ctx context.Context, tx pgx.Tx, itemID, itemDir, sourceID string, sidecars []byte, orig *movedOriginal) error {
	src, err := library.SourceByID(ctx, tx, sourceID)
	if err != nil {
		return err
	}
	if src != nil {
		if err := h.paths().KeepFolderOf(ctx, tx, src); err != nil {
			return err
		}
	}
	var path *string
	name := ""
	switch {
	case orig != nil:
		path, name = &orig.path, orig.name
	case src != nil && library.IsOriginalName(src.Filename):
		name = src.Filename
	case src != nil:
		name = library.OriginalName(src.Filename, 0)
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemsources SET recordedat = COALESCE(recordedat, now()), recorddir = $2,
			sidecars = $3, arrivalpath = COALESCE($4, arrivalpath), filename = COALESCE(NULLIF($5, ''), filename),
			librarypath = NULL, modifiedat = now()
		WHERE id = $1`, sourceID, library.SourceDir(itemDir, sourceID), sidecars, path, name); err != nil {
		return err
	}
	if orig == nil {
		return nil
	}
	// The asset of the title's file is of the original the source records,
	// and has its size: the size a scan once saw may be of the file before it
	// was all there, or none.
	_, err = tx.Exec(ctx, `UPDATE com_nalet_katalog_playbackassets a SET path = $3, sourceid = $2::varchar,
			sizebytes = COALESCE((SELECT s.sizebytes FROM com_nalet_katalog_itemsources s WHERE s.id = $2::varchar), a.sizebytes)
		WHERE a.item_id = $1 AND COALESCE(a.kind, 'primary') = 'primary' AND (a.sourceid = $2::varchar OR (a.sourceid IS NULL AND a.path = $4))`,
		itemID, sourceID, orig.path, orig.from)
	return err
}

// takeIn records the version taken in of the payload in (takenIn): the run
// renamed the original into the version's folder want with its version.json,
// and built no package. It holds when the version is the one the item
// builds, version.json and the source's record hold as for a package
// (versionRecordOf), the folder has no .complete, and the original is the
// source's, in the folder (movedOriginalOf). One transaction records the
// version taken (its folder, its sources), its source recorded where its
// original lies now, with the asset of the title's file, and the source's
// probe. The title plays from its original as one without a package does:
// nothing is announced. A version taken in already is the same answer; one
// complete is stale.
func (h *Handlers) takeIn(ctx context.Context, pl library.Place, itemDir, want string, v *library.Version, in v2Payload) (map[string]any, error) {
	itemID := pl.ID
	answer := map[string]any{"itemId": itemID, "versionId": in.VersionID, "takenIn": true, "current": false,
		"superseded": nil, "packagedAssetWritten": false, "subtitlesWritten": 0, "audioTracks": 0}
	switch v.State {
	case library.VersionTaken:
		return answer, nil
	case library.VersionComplete:
		return nil, stale("version %s is complete, with its package: it is taken in no more", in.VersionID)
	}
	if _, err := storage.Lstat(filepath.Join(want, library.CompleteFile)); err == nil {
		return nil, brokenChain("a version taken in has no package, and %s holds its %s", want, library.CompleteFile)
	}
	ver, sources, err := versionRecordOf(itemDir, want, in)
	if err != nil {
		return nil, err
	}
	orig, err := h.movedOriginalOf(ctx, itemID, want, ver, in)
	if err != nil {
		return nil, err
	}
	sidecars, err := json.Marshal(in.Sidecars)
	if err != nil {
		return nil, err
	}
	if in.Sidecars == nil {
		sidecars = []byte("[]")
	}
	tx, err := h.d.Store.Pool().Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	if err := library.LockItem(ctx, tx, itemID); err != nil {
		return nil, err
	}
	if err := h.notMoved(ctx, tx, pl); err != nil {
		return nil, err
	}
	cur, err := library.VersionByID(ctx, tx, in.VersionID)
	if err != nil {
		return nil, err
	}
	switch {
	case cur != nil && cur.State == library.VersionTaken:
		return answer, nil
	case cur == nil || cur.State != library.VersionBuilding:
		return nil, stale("version %s is no longer being built", in.VersionID)
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemversions SET state = 'taken', dir = $2, sourceids = $3, modifiedat = now()
		WHERE id = $1 AND state = 'building'`, in.VersionID, want, sources); err != nil {
		if library.IsTakenRefused(err) {
			return nil, errNoTakeIn
		}
		return nil, err
	}
	if err := h.recordTheSource(ctx, tx, itemID, itemDir, in.SourceID, sidecars, orig); err != nil {
		return nil, err
	}
	if _, err := sourceprobe.Fill(ctx, tx, itemID, sourceFromManifest(in.Source)); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return answer, nil
}

// versionAnswer is the answer to a version taken already: what its taking
// said. It asks through q: in the taking's transaction, the transaction's own.
func (h *Handlers) versionAnswer(ctx context.Context, q library.Querier, itemID, versionID string,
	pkg map[string]any) (map[string]any, error) {
	var old *string
	if err := q.QueryRow(ctx, `SELECT id FROM com_nalet_katalog_itemversions WHERE supersededby = $1
		ORDER BY supersededat DESC NULLS LAST LIMIT 1`, versionID).Scan(&old); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	answer := map[string]any{"itemId": itemID, "versionId": versionID, "current": true, "superseded": nil,
		"packagedAssetWritten": true, "subtitlesWritten": len(packageSubtitles(pkg)),
		"audioTracks": len(asListOfMap(asMap(pkg["renditions"])["audio"]))}
	if old != nil {
		answer["superseded"] = *old
	}
	return answer, nil
}

// packageSubtitles are the package's subtitle renditions a row is written
// for: those made of a stream of the source, not of a subtitle file beside it
// (fromSidecar), whose rows keep pointing at the file.
func packageSubtitles(pkg map[string]any) []map[string]any {
	var out []map[string]any
	for _, s := range asListOfMap(pkg["subtitles"]) {
		if from := asString(s["fromSidecar"]); from != nil && *from != "" {
			continue
		}
		out = append(out, s)
	}
	return out
}

// writePackaged replaces, in tx, the item's packaged asset with the one of the
// version (package.json is its record) and the package's subtitles with the
// version's, each with the styled original the package keeps beside it, and
// the title's fonts with the package's (library.SyncStyled); it answers how
// many subtitles it wrote. Every subtitle is
// written not default: which one comes on is the clients' to decide. The
// subtitles attached to the title go on with a version of the same file, and
// go with the package's otherwise (library.CarryAttached).
func (h *Handlers) writePackaged(ctx context.Context, tx pgx.Tx, itemID, itemDir, versionDir, versionID string,
	pkg map[string]any) (int, error) {
	if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_playbackassets WHERE item_id = $1 AND kind = 'packaged'`, itemID); err != nil {
		return 0, err
	}
	r := library.PackagedRowOf(pkg)
	if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_playbackassets
		(id, item_id, path, codec, resolution, bitratekbps, sizebytes, isprimary, kind, audiocodec, audiolanguage,
		 audiochannels, audiobitratekbps, audiotrackcount, subtitletrackcount, durationms, versionid)
		VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, $5, $6, false, 'packaged', $7, $8, $9, $10, $11, $12, $13, $14)`,
		itemID, filepath.Join(versionDir, library.PackageFile), r.Codec, r.Resolution, r.BitrateKbps, r.SizeBytes,
		r.AudioCodec, r.AudioLanguage, r.AudioChannels, r.AudioBitrateKbps, r.AudioTracks, r.SubtitleTracks, r.DurationMs,
		versionID); err != nil {
		return 0, err
	}
	// The package's rows go, those of every version and of the legacy
	// package store; a subtitle file's row beside the source stays, and so
	// does an attached subtitle carried over to this version.
	carried, err := library.CarryAttached(ctx, tx, itemID, versionDir, versionID)
	if err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `SELECT id, path FROM com_nalet_katalog_subtitleassets WHERE item_id = $1`, itemID)
	if err != nil {
		return 0, err
	}
	var gone []string
	versions := filepath.Join(itemDir, "versions")
	for rows.Next() {
		var id, path string
		if err := rows.Scan(&id, &path); err != nil {
			rows.Close()
			return 0, err
		}
		if slices.Contains(carried, id) {
			continue
		}
		if library.Within(versions, path) || underRoot(h.d.Cfg.PackagesRoot, path) {
			gone = append(gone, id)
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(gone) > 0 {
		if _, err := tx.Exec(ctx, `DELETE FROM com_nalet_katalog_subtitleassets WHERE id = ANY($1)`, gone); err != nil {
			return 0, err
		}
	}
	written := 0
	for _, s := range packageSubtitles(pkg) {
		rel := asString(s["path"])
		if rel == nil || *rel == "" {
			continue
		}
		label := asString(s["name"])
		if label == nil || strings.TrimSpace(*label) == "" {
			label = asString(s["title"])
		}
		label = library.FitLabel(label) // the column's width: a long title is cut, not the package refused
		forced, _ := s["forced"].(bool)
		if _, err := tx.Exec(ctx, `INSERT INTO com_nalet_katalog_subtitleassets
			(id, item_id, path, format, lang, label, isdefault, isforced)
			VALUES (gen_random_uuid()::varchar, $1, $2, $3, $4, $5, false, $6)`,
			itemID, filepath.Join(versionDir, *rel), asString(s["format"]), asString(s["language"]), label, forced); err != nil {
			return 0, err
		}
		written++
	}
	// A styled subtitle's script beside its WebVTT file, and the fonts the
	// package carries (migration 053): what a player that draws styles opts
	// into. Never a reason for the version not to complete: what of them the
	// catalog cannot keep is left out and logged (library.KeepStyled).
	library.KeepStyled(ctx, tx, itemID, versionDir, versionID, pkg)
	return written, nil
}

// tracksManifest is the package's word on its source's tracks in the terms
// sourcetracks reads (a legacy manifest's): each audio rendition at the
// ordinal of the stream it was made from among the source's audio streams,
// each subtitle made of a stream at its ordinal among the subtitle streams,
// by the source record's streams (its sourceStreamIndex); one made of a
// subtitle file beside the source is no stream of it. A rendition whose
// stream the record does not list counts by its place, as a legacy manifest's
// does.
func tracksManifest(pkg map[string]any, sourceDir string) map[string]any {
	ordinals := map[string]map[int64]int{}
	if src, err := readRecord(filepath.Join(sourceDir, "source.json")); err == nil {
		n := map[string]int{}
		for _, s := range asListOfMap(src["streams"]) {
			typ := ""
			if t := asString(s["type"]); t != nil {
				typ = *t
			}
			idx, ok := asLong(s["index"])
			if !ok || (typ != "audio" && typ != "subtitle") {
				continue
			}
			if ordinals[typ] == nil {
				ordinals[typ] = map[int64]int{}
			}
			ordinals[typ][idx] = n[typ]
			n[typ]++
		}
	}
	ordinalOf := func(kind string, r map[string]any) (int, bool) {
		if idx, ok := asLong(r["sourceStreamIndex"]); ok {
			o, ok := ordinals[kind][idx]
			return o, ok
		}
		return 0, false
	}
	out := map[string]any{}
	ren := asMap(pkg["renditions"])
	if list, ok := ren["audio"].([]any); ok {
		audio := []any{}
		for i, e := range list {
			a, ok := e.(map[string]any)
			if !ok {
				continue
			}
			c := map[string]any{"language": a["language"], "title": a["title"], "ordinal": i}
			if o, ok := ordinalOf("audio", a); ok {
				c["ordinal"] = o
			}
			audio = append(audio, c)
		}
		out["renditions"] = map[string]any{"audio": audio}
	}
	if list, ok := pkg["subtitles"].([]any); ok {
		subs := []any{}
		for _, e := range list {
			s, ok := e.(map[string]any)
			if !ok {
				continue
			}
			c := map[string]any{"id": s["id"], "language": s["language"], "title": s["title"], "format": s["format"],
				"forced": s["forced"]}
			if from := asString(s["fromSidecar"]); from != nil && *from != "" {
				c["external"] = true
			} else if o, ok := ordinalOf("subtitle", s); ok {
				c["ordinal"] = o
			}
			subs = append(subs, c)
		}
		out["subtitles"] = subs
	}
	return out
}

// unlessAway is the refusal err of what a worker made of the title itemID, or
// why its storage was away since: what could not be read then says nothing of
// what was made, which stays where it is, and the worker hands it over again.
// Any other error, and none, is err.
func (h *Handlers) unlessAway(ctx context.Context, itemID string, since time.Time, err error) error {
	var no *refused
	if !errors.As(err, &no) {
		return err
	}
	away, asked := h.paths().WasAway(ctx, h.d.Store.Pool(), itemID, since)
	if asked != nil {
		return asked
	}
	if away != nil {
		return away
	}
	return err
}

// dropRefusedVersion moves the folder of a version the catalog refused out of
// the record, into the work folder's legacy/, which the sweep empties after
// its grace: a version folder the catalog does not keep is no record. A
// version the catalog keeps (complete, superseded, removed) is never moved.
// An original never goes with the folder: the one a run renamed into it (or
// to named, where the payload says it lies in the item's folder) is put back
// where the catalog says it lies first (returnOriginal), and a folder whose
// original cannot be put back stays where it is. Of a version taken in, the
// folder stays with its version.json, its original and the subtitles
// attached to it, and only the package a run added to it goes out
// (dropRefusedPackage). It says what moved where, "" when nothing did.
func (h *Handlers) dropRefusedVersion(ctx context.Context, itemID, versionID, named string) string {
	if !library.ValidID(versionID) {
		return ""
	}
	pool := h.d.Store.Pool()
	pl, err := library.PlaceOf(ctx, pool, itemID)
	if err != nil {
		return ""
	}
	v, err := library.VersionByID(ctx, pool, versionID)
	if err != nil || (v != nil && (v.ItemID != itemID || (v.State != library.VersionBuilding && v.State != library.VersionTaken))) {
		return ""
	}
	p := h.paths().Of(pl)
	itemDir := p.ItemDir(pl)
	dir := library.VersionDir(itemDir, versionID)
	to := filepath.Join(p.LegacyDay(time.Now()), "refused", itemID+"-"+versionID+"-"+library.NewID()[:8])
	if v != nil && v.State == library.VersionTaken {
		if moved := dropRefusedPackage(dir, to); moved > 0 {
			return fmt.Sprintf("the package added to the version taken in (%d of its files and folders) is moved out of "+
				"the record, to %s; the version keeps its original", moved, to)
		}
		return ""
	}
	back, ok := h.returnOriginal(ctx, itemID, itemDir, dir, named)
	if !ok {
		return "the version's folder stays in the record: it holds an original that cannot be put back where the catalog says it lies"
	}
	if fi, err := storage.Lstat(dir); err != nil || !fi.IsDir() {
		return back
	}
	if back != "" {
		back += "; "
	}
	if err := library.MkdirAll(filepath.Dir(to)); err != nil {
		log.Printf("packagingComplete: the refused version %s cannot be moved out of the record: %v", dir, err)
		return strings.TrimSuffix(back, "; ")
	}
	if err := storage.Rename(dir, to); err != nil {
		log.Printf("packagingComplete: the refused version %s cannot be moved out of the record: %v", dir, err)
		return strings.TrimSuffix(back, "; ")
	}
	return back + "the version's folder is moved out of the record, to " + to
}

// returnOriginal puts the original a refused run renamed into the version's
// folder dir (or to named, where the payload says it lies in the item's
// folder itemDir) back where the catalog says it lies: its arrival, as the
// asset of the title's file and its source say until a version of it is
// taken. The original is the file there, beside the version's record, that
// is the source's (its size, its quick hash), whatever it is named; it goes
// back when nothing lies at its place. It says what it put back, and
// reports whether the folder holds no file that may be an original any
// more: one with several, with a file that is not the source's, with an
// original the catalog names no other place for, or whose place is taken,
// keeps it.
func (h *Handlers) returnOriginal(ctx context.Context, itemID, itemDir, dir, named string) (string, bool) {
	names, err := library.MayBeOriginals(dir)
	if err != nil {
		log.Printf("packagingComplete: the refused version %s cannot be read: %v", dir, err)
		return "", false
	}
	found := map[string]bool{}
	for _, n := range names {
		found[filepath.Join(dir, n)] = true
	}
	if path := filepath.Clean(named); named != "" && filepath.IsAbs(named) && library.Within(itemDir, path) {
		if fi, err := storage.Lstat(path); err == nil && fi.Mode().IsRegular() {
			found[path] = true
		}
	}
	if len(found) == 0 {
		return "", true
	}
	keep := func(why string) (string, bool) {
		log.Printf("packagingComplete: the refused version %s keeps its folder in the record: %s", dir, why)
		return "", false
	}
	src, err := library.PrimarySource(ctx, h.d.Store.Pool(), itemID)
	if err != nil {
		return keep(err.Error())
	}
	var original string
	for path := range found {
		ok := false
		if src != nil {
			if size, qh1, err := library.QH1(path); err == nil && size == src.SizeBytes && (src.QH1 == nil || qh1 == *src.QH1) {
				ok = true
			}
		}
		switch {
		case ok && original == "":
			original = path
		case ok:
			return keep(fmt.Sprintf("it holds more than one file of source %s", src.ID))
		case library.Within(dir, path):
			return keep(fmt.Sprintf("%s may be an original, and it is no file of the title's source", path))
		default:
			log.Printf("packagingComplete: %s stays where the refused run of version %s put it: it is no file of the title's source",
				path, dir)
		}
	}
	if original == "" {
		return "", true // nothing in the folder may be an original
	}
	switch {
	case src.ArrivalPath == nil:
		return keep("the catalog names no place for its original " + original)
	case h.paths().InRecord(*src.ArrivalPath):
		return keep("the catalog has the original in the record, at " + *src.ArrivalPath)
	}
	to := filepath.Clean(*src.ArrivalPath)
	if _, err := storage.Lstat(to); err == nil {
		return keep(fmt.Sprintf("a file lies at %s, where its original %s goes back", to, original))
	}
	if err := library.MkdirAll(filepath.Dir(to)); err != nil {
		return keep(err.Error())
	}
	if err := storage.Rename(original, to); err != nil {
		return keep(err.Error())
	}
	return "its original is put back at " + to, true
}

// dropRefusedPackage moves the package a refused run added to the folder dir
// of a version taken in out of the record, to the folder to: the files and
// folders of a package and its chain (.complete first), the version's
// record, its original and the subtitles attached to it (in its subs/, no
// files of a package: library.MovePackageSubs) staying, as they were before
// the package came. It answers how many it moved.
func dropRefusedPackage(dir, to string) int {
	moved := 0
	for _, name := range []string{library.CompleteFile, library.PackageFile, library.SumsFile, "hls", "subs", "trickplay", "trailers"} {
		from := filepath.Join(dir, name)
		if _, err := storage.Lstat(from); err != nil {
			continue
		}
		if err := library.MkdirAll(to); err != nil {
			log.Printf("packagingComplete: the package added to %s cannot be moved out of the record: %v", dir, err)
			return moved
		}
		if name == "subs" {
			n, err := library.MovePackageSubs(from, filepath.Join(to, name))
			moved += n
			if err != nil {
				log.Printf("packagingComplete: %s cannot be moved out of the record: %v", from, err)
				return moved
			}
			continue
		}
		if err := storage.Rename(from, filepath.Join(to, name)); err != nil {
			log.Printf("packagingComplete: %s cannot be moved out of the record: %v", from, err)
			return moved
		}
		moved++
	}
	return moved
}

func asList(o any) []any {
	l, _ := o.([]any)
	return l
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// extraPackagingCompleteV2 serves the v2 payload of POST
// /api/extras/{id}/packaging-complete (2.6), for the live extra x of the
// title it: extraDir is ExtraDir(the title, the extra), its chain holds as a
// version's does (.complete, package.json, its packageId) and extra.json
// names the extra. The extra is then recorded, ready (one whose file is
// missing stays missing), its package's folder its record's, with what its
// top rendition and package.json say; announced on catalog.extra.packaged. An
// extra recorded already is written once: its own package again is the same
// answer, another is stale (409). A refused folder of an extra not recorded
// is moved out of the record.
func (h *Handlers) extraPackagingCompleteV2(w http.ResponseWriter, r *http.Request, x *model.Extra, it *model.Item,
	raw map[string]any) {
	ctx := reqCtx(r)
	var in v2Payload
	if b, err := json.Marshal(raw); err != nil || json.Unmarshal(b, &in) != nil {
		writeError(w, http.StatusBadRequest, "the body is no v2 payload")
		return
	}
	for _, f := range [][2]string{{"extraId", in.ExtraID}, {"extraDir", in.ExtraDir}, {"packageId", in.PackageID},
		{"complete", in.Complete}} {
		if strings.TrimSpace(f[1]) == "" {
			writeError(w, http.StatusBadRequest, "the v2 payload names no "+f[0])
			return
		}
	}
	if h.inThisContainer(w, &in.ExtraDir) {
		return
	}
	began := time.Now()
	done, pkg, err := h.takeExtra(ctx, x, in)
	err = h.unlessAway(ctx, x.ItemID, began, err)
	if libraryAway(w, "extraPackagingComplete: "+x.ID, err) {
		return
	}
	var no *refused
	switch {
	case errors.As(err, &no):
		if moved := h.dropRefusedExtra(ctx, x); moved != "" {
			no.reason += "; the extra's folder is moved out of the record, to " + moved
		}
		log.Printf("extraPackagingComplete: extra %s refused: %s", x.ID, no.reason)
		writeError(w, no.status, no.reason)
		return
	case errors.Is(err, store.ErrExtraGone):
		writeError(w, http.StatusNotFound, "no such extra: "+x.ID)
		return
	case err != nil:
		log.Printf("extraPackagingComplete: %s: %v", x.ID, err)
		writeError(w, http.StatusInternalServerError, "the package could not be recorded: "+err.Error())
		return
	}
	if done.State == model.ExtraReady {
		ev := events.ExtraPackagedEvent{ItemEvent: events.NewItemEvent(done.ItemID), ExtraID: done.ID, Kind: done.Kind}
		ev.Type, ev.Step, ev.Status, ev.Source = it.Type, "extra", "done", "katalog-manager"
		h.d.Events.Emit(ctx, events.TopicExtraPackaged, done.ID, ev)
	}
	var duration *int64
	if d, ok := asLong(pkg["durationMs"]); ok && d >= 0 {
		duration = &d
	}
	writeJSON(w, http.StatusOK, map[string]any{"extraId": x.ID, "itemId": done.ItemID, "packaged": true, "durationMs": duration})
}

// takeExtra validates and records the extra's folder of the payload in (see
// extraPackagingCompleteV2): the extra as it is after, and its package.json.
func (h *Handlers) takeExtra(ctx context.Context, x *model.Extra, in v2Payload) (*model.Extra, map[string]any, error) {
	pool := h.d.Store.Pool()
	if in.ExtraID != x.ID {
		return nil, nil, stale("the payload is of extra %s, not %s", in.ExtraID, x.ID)
	}
	pl, err := library.PlaceOf(ctx, pool, x.ItemID)
	var unplaced *library.Unplaced
	if errors.As(err, &unplaced) {
		return nil, nil, stale("the extra's title has no folder in the library: %s", unplaced.Reason)
	}
	if err != nil {
		return nil, nil, err
	}
	p := h.paths().Of(pl)
	want := library.ExtraDir(p.ItemDir(pl), x.ID)
	if filepath.Clean(in.ExtraDir) != want {
		return nil, nil, stale("extraDir is %s, and the extra's folder is %s", in.ExtraDir, want)
	}
	if err := p.Present(); err != nil { // as in takeVersion
		return nil, nil, err
	}
	var recorded bool
	var packageID *string
	if err := pool.QueryRow(ctx, `SELECT recordedat IS NOT NULL, packageid FROM com_nalet_katalog_itemextras WHERE id = $1`,
		x.ID).Scan(&recorded, &packageID); err != nil {
		return nil, nil, err
	}
	pkg, _, err := chainOf(want, in.Complete, in.PackageID)
	if err != nil {
		if recorded {
			return nil, nil, &refused{status: http.StatusConflict, reason: "the extra is recorded already, written once: " + err.Error()}
		}
		return nil, nil, err
	}
	rec, err := readRecord(filepath.Join(want, library.ExtraFile))
	if err != nil {
		return nil, nil, err
	}
	if id := asString(rec["extraId"]); id == nil || *id != x.ID {
		return nil, nil, brokenChain("extra.json names extra %s, not %s", deref(id), x.ID)
	}
	if recorded {
		if packageID == nil || *packageID != in.PackageID {
			return nil, nil, stale("the extra is recorded with package %s, written once; add the file again as a new extra",
				deref(packageID))
		}
		return x, pkg, nil
	}
	video := asListOfMap(asMap(pkg["renditions"])["video"])
	if len(video) == 0 {
		return nil, nil, brokenChain("package.json names no video rendition")
	}
	top := video[0]
	for _, v := range video[1:] {
		h1, _ := asInt(v["height"])
		h0, _ := asInt(top["height"])
		if h1 > h0 {
			top = v
		}
	}
	ep := store.ExtraPackage{Path: want, VideoCodec: asString(top["codec"])}
	if d, ok := asLong(pkg["durationMs"]); ok && d >= 0 {
		ep.DurationMs = &d
	}
	if wd, ok := asInt(top["width"]); ok && wd > 0 {
		v := int32(wd)
		ep.Width = &v
	}
	if ht, ok := asInt(top["height"]); ok && ht > 0 {
		v := int32(ht)
		ep.Height = &v
	}
	if peak, ok := asLong(pkg["peakBandwidthBps"]); ok && peak > 0 {
		ep.PeakBandwidthBps = &peak
	}
	if n, ok := asLong(pkg["sizeBytes"]); ok && n >= 0 {
		ep.SizeBytes = &n
	}
	if err := h.notMoved(ctx, pool, pl); err != nil {
		return nil, nil, err
	}
	done, err := h.d.Store.RecordExtraPackage(ctx, x.ID, ep, in.PackageID)
	if err == nil {
		if over := store.PlaceOver(ctx, pool, x.ItemID, x.ID); over != nil {
			log.Printf("extraPackagingComplete: the room promised to %s ends by itself: %v", x.ID, over)
		}
	}
	return done, pkg, err
}

// dropRefusedExtra moves the folder of a refused extra out of the record,
// unless the extra is recorded (written once, it stays). It answers where
// the folder went, "" when nothing moved.
func (h *Handlers) dropRefusedExtra(ctx context.Context, x *model.Extra) string {
	pool := h.d.Store.Pool()
	var recorded bool
	if err := pool.QueryRow(ctx, `SELECT recordedat IS NOT NULL FROM com_nalet_katalog_itemextras WHERE id = $1`, x.ID).
		Scan(&recorded); err != nil || recorded {
		return ""
	}
	pl, err := library.PlaceOf(ctx, pool, x.ItemID)
	if err != nil {
		return ""
	}
	p := h.paths().Of(pl)
	dir := library.ExtraDir(p.ItemDir(pl), x.ID)
	if fi, err := storage.Lstat(dir); err != nil || !fi.IsDir() {
		return ""
	}
	to := filepath.Join(p.LegacyDay(time.Now()), "refused", "extra-"+x.ID+"-"+library.NewID()[:8])
	if err := library.MkdirAll(filepath.Dir(to)); err != nil || storage.Rename(dir, to) != nil {
		log.Printf("extraPackagingComplete: the refused extra %s cannot be moved out of the record", dir)
		return ""
	}
	return to
}
