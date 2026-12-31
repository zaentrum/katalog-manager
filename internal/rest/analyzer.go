package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/sourceprobe"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// claimItem is one per-item analyzer detail row (returned by getAnalyzeItem).
// The JSON is hand-marshalled to reproduce the Java LinkedHashMap field order
// and the conditional presence of seriesTitle.
type claimItem struct {
	ID            string
	Type          string
	Title         string
	Year          *int32
	DurationMs    *int64
	Path          *string
	SeasonNumber  *int32
	EpisodeNumber *int32
	SeriesTitle   *string
	includeSeries bool
	SeriesTmdbID  *string
	MovieTmdbID   *string
	// Whether the item has its OWN artwork of each kind (ignoring the series
	// fallback), so the analyzer only extracts a keyframe for genuine gaps.
	HasOwnPoster   bool
	HasOwnBackdrop bool
	// The languages an admin set for the source's tracks, which the packager
	// labels them with, and the subtitle files beside the source, which it
	// packages as subtitles; each key left out when there is none, as a
	// packager that reads neither expects.
	TrackLanguages []trackLanguage
	SubtitleFiles  []subtitleFile
	// The subtitle files cannot be told now and are left out, for a worker that
	// reads none: a packager that finds it said waits and reads again.
	SubtitleFilesWithheld bool
	// With the setting library.layout=v2, where the item's records go and
	// what the run works on; left out otherwise, and the workers keep their
	// legacy ways.
	Library *itemLibrary
	// Which match the TMDB ids are of, an episode's its series': the analyzer
	// gives it back with the marks it looked up by them (putSegments). Left out
	// of a title without a match.
	MatchRevision *int32
}

// trackLanguage is an admin's language of a track of the item's source: kind
// audio or subtitle, ordinal its place among the source's streams of the
// kind in ffprobe's order (0 first), language an ISO 639-2 code.
type trackLanguage struct {
	Kind     string `json:"kind"`
	Ordinal  int32  `json:"ordinal"`
	Language string `json:"language"`
}

// subtitleFile is a subtitle file the scanner found beside the source
// (<video>.<lang>.srt|vtt|ass|ssa): its absolute path on the library
// storage, as the workers see it too, its language as an ISO 639-2 code (und
// when its name gives none), its label, and whether it is forced (a JSON
// boolean; the scanner records no file forced). The packager converts it to
// WebVTT and packages it after the source's own subtitles, never as the
// default unless forced.
type subtitleFile struct {
	ID       string `json:"id"` // its subtitle asset's id, which packaging-complete maps the file's rendition back to
	Path     string `json:"path"`
	Language string `json:"language"`
	Label    string `json:"label"`
	Forced   bool   `json:"forced"`
}

// MarshalJSON preserves key order and the conditional seriesTitle key.
func (c claimItem) MarshalJSON() ([]byte, error) {
	var b []byte
	b = append(b, '{')
	w := func(key string, val any, more bool) error {
		kb, _ := json.Marshal(key)
		vb, err := json.Marshal(val)
		if err != nil {
			return err
		}
		b = append(b, kb...)
		b = append(b, ':')
		b = append(b, vb...)
		if more {
			b = append(b, ',')
		}
		return nil
	}
	if err := w("id", c.ID, true); err != nil {
		return nil, err
	}
	_ = w("type", c.Type, true)
	_ = w("title", c.Title, true)
	_ = w("year", c.Year, true)
	_ = w("durationMs", c.DurationMs, true)
	_ = w("path", c.Path, true)
	_ = w("seasonNumber", c.SeasonNumber, true)
	_ = w("episodeNumber", c.EpisodeNumber, true)
	if c.includeSeries {
		_ = w("seriesTitle", c.SeriesTitle, true)
	}
	_ = w("seriesTmdbId", c.SeriesTmdbID, true)
	_ = w("movieTmdbId", c.MovieTmdbID, true)
	_ = w("hasOwnPoster", c.HasOwnPoster, true)
	_ = w("hasOwnBackdrop", c.HasOwnBackdrop, false)
	if c.MatchRevision != nil {
		b = append(b, ',')
		_ = w("matchRevision", *c.MatchRevision, false)
	}
	if len(c.TrackLanguages) > 0 {
		b = append(b, ',')
		if err := w("trackLanguages", c.TrackLanguages, false); err != nil {
			return nil, err
		}
	}
	if len(c.SubtitleFiles) > 0 {
		b = append(b, ',')
		if err := w("subtitleFiles", c.SubtitleFiles, false); err != nil {
			return nil, err
		}
	}
	if c.SubtitleFilesWithheld {
		b = append(b, ',')
		_ = w("subtitleFilesWithheld", true, false)
	}
	if c.Library != nil {
		b = append(b, ',')
		if err := w("library", c.Library, false); err != nil {
			return nil, err
		}
	}
	b = append(b, '}')
	return b, nil
}

// getAnalyzeItem is the single-item detail lookup the event-driven workers use.
// Since the pipeline is now Kafka-triggered (no batch claim), a worker consumes
// an item event and fetches the FULL per-item detail by id here: primary path,
// season/episode coords, series title, and the TMDB ids the tidb pass and
// output naming need. Returns the same rich shape the old batch claim returned
// (claimItem with seriesTitle), so workers get everything in one call. 404 when
// there is no primary asset. The record names the languages an admin set for
// the source's tracks (trackLanguages) and the subtitle files beside it
// (subtitleFiles), the packager's to label and package.
func (h *Handlers) getAnalyzeItem(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	it := claimItem{includeSeries: true}
	// Before the ids: a match made between the two has the marks looked up by
	// them refused, and looked up again.
	revision, _, err := h.d.Store.MatchLookedUpBy(reqCtx(r), h.d.Store.Pool(), id)
	if err != nil {
		log.Printf("getAnalyzeItem: the match of %s: %v", id, err)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	it.MatchRevision = revision
	err = h.d.Store.Pool().QueryRow(reqCtx(r), `
		SELECT i.id, i.type, i.title, i.year, i.durationms, p.path,
		       i.seasonnumber, i.episodenumber,
		       series_item.title     AS series_title,
		       series_ext.externalid AS series_tmdb_id,
		       self_ext.externalid   AS movie_tmdb_id,
		       EXISTS(SELECT 1 FROM com_nalet_katalog_itemartworkdata a WHERE a.item_id = i.id AND a.kind = 'poster')   AS has_own_poster,
		       EXISTS(SELECT 1 FROM com_nalet_katalog_itemartworkdata a WHERE a.item_id = i.id AND a.kind = 'backdrop') AS has_own_backdrop
		FROM com_nalet_katalog_items i
		JOIN com_nalet_katalog_playbackassets p ON p.item_id = i.id AND p.isprimary = true
		LEFT JOIN com_nalet_katalog_items parent_item ON parent_item.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items grand_item ON grand_item.id = parent_item.parent_id
		LEFT JOIN com_nalet_katalog_items series_item ON series_item.id = `+store.SeriesOfSQL("parent_item", "grand_item")+`
		LEFT JOIN com_nalet_katalog_itemexternalids series_ext ON series_ext.item_id = series_item.id AND series_ext.source = 'tmdb'
		LEFT JOIN com_nalet_katalog_itemexternalids self_ext ON self_ext.item_id = i.id AND self_ext.source = 'tmdb'
		WHERE i.id = $1 LIMIT 1`, id).Scan(
		&it.ID, &it.Type, &it.Title, &it.Year, &it.DurationMs, &it.Path,
		&it.SeasonNumber, &it.EpisodeNumber, &it.SeriesTitle, &it.SeriesTmdbID, &it.MovieTmdbID,
		&it.HasOwnPoster, &it.HasOwnBackdrop)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	// A packager handed a record without them would label and package the
	// title wrongly, so a failure to read them fails the lookup: the worker
	// asks again.
	if it.TrackLanguages, err = h.trackLanguagesOf(reqCtx(r), it.ID); err != nil {
		log.Printf("getAnalyzeItem: the track languages of %s: %v", it.ID, err)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	set, err := h.settings(reqCtx(r))
	if err != nil {
		log.Printf("getAnalyzeItem: the library's settings: %v", err)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	}
	// No title on a storage that is away is handed to a worker, and none whose
	// next step has no room.
	next := "" // the title's next step, where the room check named one
	if set.V2() {
		var answered bool
		if next, answered = h.waitsForRoom(reqCtx(r), w, it.ID); answered {
			return
		}
	}
	source := ""
	if it.Path != nil {
		source = *it.Path
	}
	subtitles, err := h.subtitleFilesOf(reqCtx(r), it.ID, source, set.V2())
	if away := (*outOfReach)(nil); errors.As(err, &away) {
		turn, err := h.packagersTurn(reqCtx(r), it.ID, away.status() == http.StatusInternalServerError)
		if err != nil {
			log.Printf("getAnalyzeItem: the steps of %s: %v", it.ID, err)
			http.Error(w, "item lookup failed", http.StatusInternalServerError)
			return
		}
		if turn {
			log.Printf("getAnalyzeItem: %s is not handed out: %s", it.ID, away.where())
			if err := h.sayWaiting(reqCtx(r), it.ID, away); err != nil {
				log.Printf("getAnalyzeItem: that %s waits could not be said on its step: %v", it.ID, err)
			}
			http.Error(w, away.Error(), away.status())
			return
		}
		// Another worker waits for no subtitle file: it reads none.
		log.Printf("getAnalyzeItem: %s is handed out without its subtitle files: %s", it.ID, away.where())
		subtitles.files, it.SubtitleFilesWithheld = nil, true
	} else if err != nil {
		log.Printf("getAnalyzeItem: the subtitle files of %s: %v", it.ID, err)
		http.Error(w, "item lookup failed", http.StatusInternalServerError)
		return
	} else if err := h.saidNoMore(reqCtx(r), it.ID); err != nil {
		log.Printf("getAnalyzeItem: that %s waits could not be taken from its steps: %v", it.ID, err)
	}
	it.SubtitleFiles = subtitles.files
	if set.V2() {
		it.Library, err = h.itemLibraryOf(reqCtx(r), it.ID)
		// The storage may have gone since the room check: the title waits as
		// if that had found it away.
		if kept := h.keepsLibraryAway(reqCtx(r), it.ID, next, err); kept != nil {
			log.Printf("getAnalyzeItem: that %s waits could not be kept: %v", it.ID, kept)
			http.Error(w, "item lookup failed", http.StatusInternalServerError)
			return
		}
		if errors.Is(err, library.ErrNoItem) {
			http.NotFound(w, r) // removed since it was read
			return
		} else if libraryAway(w, "getAnalyzeItem: the library of "+it.ID, err) {
			return
		} else if err != nil {
			log.Printf("getAnalyzeItem: the library of %s: %v", it.ID, err)
			http.Error(w, "item lookup failed", http.StatusInternalServerError)
			return
		}
		// An original a run renamed into a version's folder whose handover
		// was lost is read there: none is sent where nothing is.
		if it.Path != nil {
			at := h.whereTheOriginalLies(reqCtx(r), it.ID, *it.Path)
			it.Path = &at
		}
	}
	writeJSON(w, http.StatusOK, it)
}

// trackLanguagesOf are the languages an admin set for the tracks of the
// item's source, as the worker record names them; none on a catalog without
// migration 037.
func (h *Handlers) trackLanguagesOf(ctx context.Context, itemID string) ([]trackLanguage, error) {
	ls, err := h.d.Store.TrackLanguages(ctx, itemID)
	if err != nil {
		return nil, err
	}
	out := make([]trackLanguage, 0, len(ls))
	for _, l := range ls {
		out = append(out, trackLanguage{Kind: l.Kind, Ordinal: l.Ordinal, Language: l.Language})
	}
	return out, nil
}

// sidecarSubtitle reports whether an item's subtitle at path is a file beside
// its source, as the scanner records them, rather than one of its package's:
// it is under neither the packages root nor root, the item's package, where
// packaging-complete writes the package's subtitles.
func (h *Handlers) sidecarSubtitle(path, root string) bool {
	return !underRoot(h.d.Cfg.PackagesRoot, path) && !underRoot(root, path)
}

// analyzeItemView is the lightweight sibling-episode shape returned by
// getSiblings (id/type/title/year/duration/path only — no TMDB/series joins).
type analyzeItemView struct {
	ID         string  `json:"id"`
	Type       string  `json:"type"`
	Title      string  `json:"title"`
	Year       *int32  `json:"year"`
	DurationMs *int64  `json:"durationMs"`
	Path       *string `json:"path"`
}

// getSteps ports AnalyzerController#stepsForItem: {itemId, steps:{step:status}}.
// takesUnstoredSteps says that the report of a failed analysis (failItem) takes
// the steps whose segments are not stored: the analyzer asks before it sends
// them that way.
func (h *Handlers) getSteps(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	rows, err := h.d.Store.Pool().Query(reqCtx(r),
		`SELECT step, status FROM com_nalet_katalog_itemprocessingsteps WHERE item_id = $1`, id)
	if err != nil {
		http.Error(w, "steps lookup failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	steps := map[string]string{}
	for rows.Next() {
		var step, status string
		if err := rows.Scan(&step, &status); err != nil {
			http.Error(w, "steps scan failed", http.StatusInternalServerError)
			return
		}
		steps[step] = status
	}
	if rows.Err() != nil {
		http.Error(w, "steps scan failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "steps": steps, "takesUnstoredSteps": true})
}

// skipSteps ports AnalyzerController#markStepsNotApplicable: bulk-mark steps
// not_applicable. Missing/empty steps array -> 400; unknown step names are
// silently skipped (the batch continues).
func (h *Handlers) skipSteps(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Steps  []string `json:"steps"`
		Reason *string  `json:"reason"`
	}
	if err := decodeJSON(r, &body); err != nil {
		// Java treats a null body the same as a missing steps array.
		writeError(w, http.StatusBadRequest, "missing 'steps' array")
		return
	}
	if len(body.Steps) == 0 {
		writeError(w, http.StatusBadRequest, "missing 'steps' array")
		return
	}
	reason := "tidb_first short-circuited the per_file pipeline"
	if body.Reason != nil && trimBlank(*body.Reason) != "" {
		reason = *body.Reason
	}
	ctx := reqCtx(r)
	updated := 0
	for _, step := range body.Steps {
		if trimBlank(step) == "" {
			continue
		}
		// a step that does not apply has no end, and no fact
		if err := h.d.Steps.Report(ctx, id, step, processing.Report{Status: processing.StatusNotApplicable,
			Error: &reason, NoEnd: true}); err != nil {
			if errors.Is(err, processing.ErrNoItem) {
				writeError(w, http.StatusNotFound, err.Error()+": "+id)
				return
			}
			// Unknown step (ErrBadStep) is swallowed; a real DB error also just
			// drops this entry, matching the Java catch-and-continue semantics.
			continue
		}
		updated++
	}
	writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "updated": updated})
}

// getSiblings ports AnalyzerController#siblings: same-series same-season episode
// siblings with primary paths, limit clamped [1,12].
func (h *Handlers) getSiblings(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	limit := 5
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			limit = n
		}
	}
	if limit < 1 {
		limit = 1
	}
	if limit > 12 {
		limit = 12
	}
	if set, err := h.settings(reqCtx(r)); err == nil && set.V2() {
		h.librarySiblings(w, r, id, limit)
		return
	}
	rows, err := h.d.Store.Pool().Query(reqCtx(r), `
		SELECT s.id, s.type, s.title, s.year, s.durationms, p.path
		FROM com_nalet_katalog_items me
		JOIN com_nalet_katalog_items s ON s.parent_id = me.parent_id
		  AND s.id <> me.id
		  AND s.seasonnumber = me.seasonnumber
		  AND s.type = 'episode'
		JOIN com_nalet_katalog_playbackassets p ON p.item_id = s.id AND p.isprimary = true
		WHERE me.id = $1
		ORDER BY s.episodenumber NULLS LAST
		LIMIT $2`, id, limit)
	if err != nil {
		http.Error(w, "siblings query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := make([]analyzeItemView, 0)
	for rows.Next() {
		var it analyzeItemView
		if err := rows.Scan(&it.ID, &it.Type, &it.Title, &it.Year, &it.DurationMs, &it.Path); err != nil {
			http.Error(w, "siblings scan failed", http.StatusInternalServerError)
			return
		}
		items = append(items, it)
	}
	if rows.Err() != nil {
		http.Error(w, "siblings scan failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "items": items})
}

// librarySiblings answers getSiblings with the v2 layout: a sibling whose
// original was deleted after packaging is one too, its path the playlist of
// its current version's first audio rendition (the package's stereo AAC),
// which the analyzer's chromaprint pass reads as it reads an original; a
// sibling's original a run left in a version's folder whose handover was
// lost is read there. One whose package cannot be read, its storage being
// away, is a sibling still, its path its version's folder: the analyzer finds
// by the mark above it that the storage is not there, and does not take the
// season for one without that episode.
func (h *Handlers) librarySiblings(w http.ResponseWriter, r *http.Request, id string, limit int) {
	rows, err := h.d.Store.Pool().Query(reqCtx(r), `
		SELECT s.id, s.type, s.title, s.year, s.durationms, p.path, v.dir
		FROM com_nalet_katalog_items me
		JOIN com_nalet_katalog_items s ON s.parent_id = me.parent_id
		  AND s.id <> me.id
		  AND s.seasonnumber = me.seasonnumber
		  AND s.type = 'episode'
		LEFT JOIN LATERAL (SELECT path FROM com_nalet_katalog_playbackassets
			WHERE item_id = s.id AND isprimary = true ORDER BY id LIMIT 1) p ON true
		LEFT JOIN com_nalet_katalog_itemversions v ON v.item_id = s.id AND v.state = 'complete'
		WHERE me.id = $1 AND (p.path IS NOT NULL OR v.dir IS NOT NULL)
		ORDER BY s.episodenumber NULLS LAST, s.id
		LIMIT $2`, id, limit)
	if err != nil {
		http.Error(w, "siblings query failed", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	type sibling struct {
		analyzeItemView
		dir *string
	}
	var found []sibling
	for rows.Next() {
		var s sibling
		if err := rows.Scan(&s.ID, &s.Type, &s.Title, &s.Year, &s.DurationMs, &s.Path, &s.dir); err != nil {
			http.Error(w, "siblings scan failed", http.StatusInternalServerError)
			return
		}
		found = append(found, s)
	}
	if rows.Err() != nil {
		http.Error(w, "siblings scan failed", http.StatusInternalServerError)
		return
	}
	// The rows are read and their connection given back before each
	// original is looked for, which asks the catalog.
	rows.Close()
	items := make([]analyzeItemView, 0)
	for _, s := range found {
		it := s.analyzeItemView
		if it.Path == nil {
			if it.Path = packageAudio(*s.dir); it.Path == nil {
				continue
			}
		} else {
			at := h.whereTheOriginalLies(reqCtx(r), it.ID, *it.Path)
			it.Path = &at
		}
		items = append(items, it)
	}
	writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "items": items})
}

// packageAudio is the playlist of the first audio rendition of the version
// folder dir, as its package.json names it: nil when it names none. While the
// storage of dir is away, which says nothing of what the package names, it is
// dir.
func packageAudio(dir string) *string {
	b, err := storage.ReadFile(filepath.Join(dir, library.PackageFile))
	if library.StorageAway(err) != nil {
		return &dir
	}
	if err != nil {
		return nil
	}
	var pkg struct {
		Renditions struct {
			Audio []struct {
				Dir string `json:"dir"`
			} `json:"audio"`
		} `json:"renditions"`
	}
	if json.Unmarshal(b, &pkg) != nil || len(pkg.Renditions.Audio) == 0 || pkg.Renditions.Audio[0].Dir == "" ||
		strings.Contains(pkg.Renditions.Audio[0].Dir, "..") {
		return nil
	}
	path := filepath.Join(dir, filepath.FromSlash(pkg.Renditions.Audio[0].Dir), "playlist.m3u8")
	return &path
}

// resetSeries ports AnalyzerController#resetSeries: reset the episodes' analyzer
// steps to pending (attempts preserved), purge chromaprint segments. createdat,
// when an episode was added, is left: the newest added are listed by it.
// An episode without a file, or whose file is a disc image, is left as it is:
// nothing would run its steps. The steps reset are sent to the analyzer
// (Analyses).
// An episode whose original was deleted after packaging, or is being
// deleted, is left as it is (the analyzer reads the original, and its marks
// could not be found again): the answer counts those as originalsDeleted,
// and says why. An episode another episode's file covers is left as it is
// too: it runs no pass, its holder's run is its (its column of migration 045
// is read by name, so that a catalog without it reads none).
func (h *Handlers) resetSeries(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	ctx := reqCtx(r)
	pool := h.d.Store.Pool()

	epRows, err := pool.Query(ctx,
		`SELECT id FROM com_nalet_katalog_items i WHERE id IN (`+store.EpisodesOfSQL("$1")+`) AND to_jsonb(i)->>'coveredby' IS NULL
		 AND NOT `+processing.DiscImageOf("i.id"), id)
	if err != nil {
		http.Error(w, "series reset (episode list) failed", http.StatusInternalServerError)
		return
	}
	var episodeIDs []string
	for epRows.Next() {
		var eid string
		if err := epRows.Scan(&eid); err != nil {
			epRows.Close()
			http.Error(w, "series reset (episode scan) failed", http.StatusInternalServerError)
			return
		}
		episodeIDs = append(episodeIDs, eid)
	}
	epRows.Close()
	if epRows.Err() != nil {
		http.Error(w, "series reset (episode scan) failed", http.StatusInternalServerError)
		return
	}
	originals, err := library.OriginalsOf(ctx, pool, episodeIDs)
	if err != nil {
		http.Error(w, "series reset (originals) failed", http.StatusInternalServerError)
		return
	}
	var gone []string
	var last library.Original
	episodeIDs = slices.DeleteFunc(episodeIDs, func(e string) bool {
		o := originals[e]
		if o.Gone() {
			gone = append(gone, e)
			if last.At == nil || (o.At != nil && o.At.After(*last.At)) {
				last = o
			}
		}
		return o.State != library.OriginalPresent
	})

	// A reset once begun is finished, and its events sent, whether or not the
	// caller still waits.
	ctx = context.WithoutCancel(ctx)

	stepsReset, err := h.d.Steps.ResetForItems(ctx, episodeIDs, processing.AnalyzerSteps)
	if err != nil {
		http.Error(w, "series reset (steps) failed", http.StatusInternalServerError)
		return
	}

	segTag, err := pool.Exec(ctx, `
		DELETE FROM com_nalet_katalog_mediasegments
		WHERE source = 'chromaprint' AND item_id = ANY($1)`, episodeIDs)
	if err != nil {
		http.Error(w, "series reset (segments) failed", http.StatusInternalServerError)
		return
	}

	// Nothing else starts a waiting step: the analyzer is sent each episode,
	// as a retry sends it. The reset stands when that fails.
	if h.d.Analyses != nil {
		if _, err := h.d.Analyses.SendReset(ctx, episodeIDs); err != nil {
			log.Printf("resetSeries: the episodes of %s: %v", id, err)
		}
	}

	body := map[string]any{
		"seriesId":       id,
		"episodes":       len(episodeIDs),
		"stepsReset":     stepsReset,
		"segmentsPurged": segTag.RowsAffected(),
	}
	switch {
	case len(gone) == 1:
		body["originalsDeleted"] = 1
		body["message"] = "1 episode is left as it is: " + last.Why() + ", and the analyzer reads the original"
	case len(gone) > 1:
		at := "an unknown time"
		if last.At != nil {
			at = library.Timestamp(*last.At)
		}
		body["originalsDeleted"] = len(gone)
		body["message"] = fmt.Sprintf("%d episodes are left as they are: their originals were deleted after packaging "+
			"(the last: event %s, %s), and the analyzer reads the original", len(gone), last.EventID, at)
	}
	writeJSON(w, http.StatusOK, body)
}

// failItem serves POST /api/analyze/items/{id}/fail: the analyzer gives up on
// a title, and sends the transcoder nothing. The title's scan step fails, and
// its analysis steps that wait or run are skipped. Where the analysis was of a
// new file (replaceSource), or the title's transcode waits unsent for the
// analyzer, those steps fail instead, to be retried, and that transcode is
// sent now: encoding the title does not depend on the analysis succeeding.
//
// The body may name in unstoredSteps the analysis steps that ran and whose
// segments are not stored: they fail, to be retried, before the rest are
// skipped, but for those the catalog set waiting again meanwhile, which stay
// waiting. The answer then lists those failed in unstoredSteps, by which the
// analyzer sees that the list was taken. A name that is no analysis step
// refuses the report. All of it is one transaction.
//
// Its reasonCode says in a word why the run broke, as a step's report does,
// and is the scan step's: the run is that step's end.
func (h *Handlers) failItem(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	// The analyzer says it once: what it starts is done, whether or not it
	// waits for the answer.
	ctx := context.WithoutCancel(reqCtx(r))

	var body struct {
		Reason        *string  `json:"reason"`
		ReasonCode    string   `json:"reasonCode"`
		UnstoredSteps []string `json:"unstoredSteps"`
	}
	_ = decodeJSON(r, &body) // body optional
	reason := "unspecified analyzer error"
	if body.Reason != nil && trimBlank(*body.Reason) != "" {
		reason = *body.Reason
	}
	for _, step := range body.UnstoredSteps {
		if !slices.Contains(processing.AnalyzerSteps, step) {
			writeError(w, http.StatusBadRequest, "not an analysis step: "+step)
			return
		}
	}
	slices.Sort(body.UnstoredSteps)
	named := append([]string{}, slices.Compact(body.UnstoredSteps)...) // never NULL to the database

	// What could not be read while the title's storage was away is read again.
	if away, err := h.paths().AwayLately(ctx, h.d.Store.Pool(), id); err != nil {
		log.Printf("failItem: the storage of %s: %v", id, err)
		writeError(w, http.StatusInternalServerError, "fail (storage) failed")
		return
	} else if away {
		if err := h.waitForAnalysis(ctx, id, storage.WaitsAway, processing.AnalyzerSteps); err != nil {
			log.Printf("failItem: the steps of %s wait: %v", id, err)
			writeError(w, http.StatusInternalServerError, "fail (steps) failed")
			return
		}
		answer := map[string]any{"itemId": id, "status": processing.StatusPending, "stepsSkipped": 0, "reason": storage.WaitsAway}
		if body.UnstoredSteps != nil {
			answer["unstoredSteps"] = []string{}
		}
		writeJSON(w, http.StatusOK, answer)
		return
	}

	var waits bool
	var skipped int64
	var unstored []string
	var at string // the part that failed
	err := h.d.Steps.InTx(ctx, func(tx pgx.Tx) error {
		skipped, at = 0, "scan"
		if err := h.d.Steps.ReportIn(ctx, tx, id, "scan", processing.Report{Status: processing.StatusFailed,
			Error: &reason, ReasonCode: body.ReasonCode}); err != nil {
			return err
		}

		// to_jsonb reads dispatchedat where migration 033 added it.
		var newFile bool
		at = "read steps"
		if err := tx.QueryRow(ctx, `SELECT
			EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps
				WHERE item_id = $1 AND step = ANY($2) AND details = $3),
			EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps s
				WHERE s.item_id = $1 AND s.step = 'transcode' AND s.status = 'pending' AND to_jsonb(s)->>'dispatchedat' IS NULL)`,
			id, processing.AnalyzerSteps, processing.NewFileNote).Scan(&newFile, &waits); err != nil {
			return err
		}

		at = "unstored steps"
		var err error
		if unstored, err = h.failUnstored(ctx, tx, id, named, "segments not stored: "+reason); err != nil {
			return err
		}

		if newFile || waits {
			at = "analysis steps"
			return h.failAnalysis(ctx, tx, id, reason, named)
		}
		at = "skip steps"
		// The passes a broken run leaves are no ends of theirs (factquiet):
		// the run is one end, the scan step's.
		quiet := ", factquiet = statement_timestamp()"
		if h.d.Steps.Legacy() {
			quiet = ""
		}
		tag, err := tx.Exec(ctx, `
			UPDATE com_nalet_katalog_itemprocessingsteps
			SET status = 'skipped', finishedat = COALESCE(finishedat, now()), modifiedat = now()`+quiet+`
			WHERE item_id = $1 AND status IN ('pending','in_progress') AND step = ANY($2)
			  AND NOT (step = ANY($3::text[]))`,
			id, processing.AnalyzerSteps, named)
		skipped = tag.RowsAffected()
		return err
	})
	switch {
	case errors.Is(err, processing.ErrNoItem):
		writeError(w, http.StatusNotFound, err.Error()+": "+id)
		return
	case err != nil:
		log.Printf("failItem: %s of %s: %v", at, id, err)
		writeError(w, http.StatusInternalServerError, "fail ("+at+") failed")
		return
	}

	// A transcode that could not be sent is failed, and retried.
	if waits && h.d.Analyses != nil {
		if _, err := h.d.Analyses.SendWaitingTranscode(ctx, id); err != nil {
			log.Printf("failItem: the transcode of %s: %v", id, err)
		}
	}
	answer := map[string]any{"itemId": id, "status": "failed", "stepsSkipped": skipped}
	if body.UnstoredSteps != nil {
		answer["unstoredSteps"] = unstored
	}
	writeJSON(w, http.StatusOK, answer)
}

// failUnstored fails in tx the steps of the title whose segments are not
// stored, for why, and answers which. One that waits is left: the catalog set
// it waiting again (a series' reset, another file) or sent it again, and what
// the pass found is not its run's. A step failed already counts no failure
// again.
func (h *Handlers) failUnstored(ctx context.Context, tx pgx.Tx, itemID string, steps []string, why string) ([]string, error) {
	failed := []string{}
	for _, step := range steps {
		var status string
		var details *string // kept: they may say the step is of a new file
		err := tx.QueryRow(ctx, `SELECT status, details FROM com_nalet_katalog_itemprocessingsteps
			WHERE item_id = $1 AND step = $2 FOR UPDATE`, itemID, step).Scan(&status, &details)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		if status == processing.StatusPending {
			continue
		}
		if err := h.d.Steps.UpsertIn(ctx, tx, itemID, step, processing.StatusFailed, &why, details); err != nil {
			return nil, err
		}
		failed = append(failed, step)
	}
	return failed, nil
}

// failAnalysis fails in tx the title's analysis steps that wait or run, for
// reason, as a worker's report of a failure does, so that each is retried;
// they keep saying that they are of a new file. Those of leave are not its:
// failUnstored has seen to them.
func (h *Handlers) failAnalysis(ctx context.Context, tx pgx.Tx, itemID, reason string, leave []string) error {
	rows, err := tx.Query(ctx, `SELECT step FROM com_nalet_katalog_itemprocessingsteps
		WHERE item_id = $1 AND status IN ('pending','in_progress') AND step = ANY($2)
		  AND NOT (step = ANY($3::text[]))`, itemID, processing.AnalyzerSteps, leave)
	if err != nil {
		return err
	}
	steps, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	note := processing.NewFileNote
	for _, step := range steps {
		// the run that broke is one end, the scan step's: none of these
		if err := h.d.Steps.ReportIn(ctx, tx, itemID, step, processing.Report{Status: processing.StatusFailed,
			Error: &reason, Details: &note, NoEnd: true}); err != nil {
			return err
		}
	}
	return nil
}

// putStep ports AnalyzerController#upsertStep: the PRIMARY worker step-status
// write, with the transcode->package chain promotion.
func (h *Handlers) putStep(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	step := chi.URLParam(r, "step")
	ctx := reqCtx(r)

	var body struct {
		Status  *string `json:"status"`
		Error   *string `json:"error"`
		Details *string `json:"details"`
		// ReasonCode says in a word how the run ended, for the fact of the
		// step's end (processing.ReportedReason).
		ReasonCode string `json:"reasonCode"`
		// MatchRevision is, of the step tidb, the match it was looked up by, as
		// the item's record named it.
		MatchRevision any `json:"matchRevision"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "status is required")
		return
	}
	if body.Status == nil || trimBlank(*body.Status) == "" {
		writeError(w, http.StatusBadRequest, "status is required")
		return
	}
	status := *body.Status

	// A step that waits for its title's storage, or for room, counts nothing.
	if waits, err := h.waitsNow(ctx, id, step, status, body.Details); err != nil {
		log.Printf("putStep: the storage of item=%s step=%s: %v", id, step, err)
		writeError(w, http.StatusInternalServerError, "step upsert failed: "+err.Error())
		return
	} else if waits != "" {
		if err := h.reportedStepWaits(ctx, id, step, waits); err != nil {
			log.Printf("putStep: item=%s step=%s waits: %v", id, step, err)
			writeError(w, http.StatusInternalServerError, "step upsert failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "step": step, "status": processing.StatusPending, "reason": waits})
		return
	}

	// The end of a look-up by a match the title has no more is none.
	if read, named := asLong(body.MatchRevision); named && step == "tidb" && ended(status) {
		again, err := h.lookedUpAgain(ctx, id, status, read)
		if err != nil {
			log.Printf("putStep: the match of item=%s step=%s: %v", id, step, err)
			writeError(w, http.StatusInternalServerError, "step upsert failed: "+err.Error())
			return
		}
		if again {
			writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "step": step, "status": processing.StatusPending,
				"reason": processing.NewMatchNote})
			return
		}
	}

	details := h.namingLeftOut(ctx, id, step, status, body.Details)
	if err := h.d.Steps.Report(ctx, id, step, processing.Report{Status: status, Error: body.Error, Details: details,
		ReasonCode: body.ReasonCode}); err != nil {
		if errors.Is(err, processing.ErrBadStep) || errors.Is(err, processing.ErrBadStatus) {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
		// A late report of a title removed meanwhile.
		if errors.Is(err, processing.ErrNoItem) {
			writeError(w, http.StatusNotFound, err.Error()+": "+id)
			return
		}
		// Surface the real cause (and log it): a masked "0 rows" string once hid a
		// pgx type-deduction failure that stalled the whole analyzer pipeline.
		log.Printf("putStep: upsert item=%s step=%s status=%s failed: %v", id, step, status, err)
		writeError(w, http.StatusInternalServerError, "step upsert failed: "+err.Error())
		return
	}

	// A title whose transcode was refused, or whose transcode or package
	// failed with no attempt left, gets no package now: with the v2 layout it
	// is taken in, its original into a version of its own (best-effort, as
	// the promotion: the sweep takes in what this misses). A take-in reported
	// failed whose version was taken all the same is done.
	if (step == "transcode" || step == "package" || step == processing.StepTakeIn) && status == processing.StatusFailed &&
		h.d.TakeIn != nil {
		if _, err := h.d.TakeIn.TakeIn(ctx, []string{id}); err != nil {
			log.Printf("putStep: the take-in of %s: %v", id, err)
		}
	}

	// Chain promotion: transcode -> package (best-effort; failure swallowed).
	// With the v2 layout the package's run builds a version, made now.
	if step == "transcode" {
		switch {
		case status == processing.StatusSkipped && processing.ReportedReason(body.ReasonCode) == processing.ReasonNotVideo:
			// What is no video has no package to make and is not taken in: its
			// package step ends the same way, with no run.
			if err := h.d.Steps.ReportUnrun(ctx, id, "package", processing.Report{Status: processing.StatusSkipped,
				ReasonCode: processing.ReasonNotVideo}); err != nil {
				log.Printf("putStep: the package of item=%s, which is no video: %v", id, err)
				writeError(w, http.StatusInternalServerError, "step upsert failed: "+err.Error())
				return
			}
		case status == processing.StatusDone, status == processing.StatusNotApplicable, status == processing.StatusSkipped:
			_ = h.d.Steps.PromoteTranscodeToPackage(ctx, id, status)
			h.mintVersion(ctx, id)
		}
		// The transcoder probed the source before it planned, and says its
		// codec and resolution in the details: the source asset keeps them
		// (best-effort, as the promotion).
		if (status == processing.StatusDone || status == processing.StatusNotApplicable) && body.Details != nil {
			if _, err := sourceprobe.Fill(ctx, h.d.Store.Pool(), id, sourceprobe.FromTranscodeDetails(*body.Details)); err != nil {
				log.Printf("putStep: %v", err)
			}
		}
	}

	// A transcode, a package or a take-in that ended changes what the
	// library's compliance check finds of the title.
	if (step == "transcode" || step == "package" || step == processing.StepTakeIn) && ended(status) {
		h.touch(ctx, id)
	}

	writeJSON(w, http.StatusOK, map[string]any{"itemId": id, "step": step, "status": status})
}

// decodeJSON decodes the request body using json.Number for numbers so the
// lenient long/double coercions in segments/chapters behave like Jackson.
func decodeJSON(r *http.Request, v any) error {
	if r.Body == nil {
		return errEmptyBody
	}
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	return dec.Decode(v)
}

var errEmptyBody = errors.New("empty body")

func trimBlank(s string) string {
	// Java's isBlank() trims Unicode whitespace; ASCII trim is sufficient here.
	start, end := 0, len(s)
	for start < end && isSpace(s[start]) {
		start++
	}
	for end > start && isSpace(s[end-1]) {
		end--
	}
	return s[start:end]
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}
