package rest

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/auth"
	"github.com/zaentrum/katalog-manager/internal/details"
	"github.com/zaentrum/katalog-manager/internal/events"
	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/storageops"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// A scan can take a file before it is handed over: the title is then made by
// the file's name, and the identity that arrives second takes the name's place
// (migration 073 keeps what came from the name). The title keeps its id,
// always, and with it what others hold of it, its packages, the lists it is in
// and where someone stopped watching. What a person set, and what is recorded
// in the library, gives way to nothing: where that contradicts the hand-over,
// the title stays as it is and the answer says why, as it does where nothing
// says where the title's identity came from. It is no refusal: who hands a file
// over may delete it when it is told that the library holds its title already,
// and the title plays that very file.
//
//   - ids: a title without any gets those handed over; those the file's name
//     matched give way to them, with the texts and images of a match they do
//     not confirm;
//   - a series: an episode goes to the series the hand-over names. The series
//     it is in takes the ids when it has none, or when it was made for this
//     file alone; else the episode moves, to the series that has them or to one
//     made of them, and the series the scan made is removed when it is empty;
//   - numbers, and the episodes the file covers, are those handed over.
//
// Everything is written in one transaction, under the locks an ingest and a
// scan take on the path, or not at all.

// handedBy names an ingest in the deletion log.
const handedBy = "katalog-manager/ingest"

// sourceHandOver is the source of the event that has a title looked up again by
// the identity it was handed over with, which sends it no further: its own run
// did, or does.
const sourceHandOver = "handover"

// takenOver is what a hand-over changed of the title held at its path.
type takenOver struct {
	what    []string // what was taken over, in the answer's words
	why     []string // why something was not
	made    []madeItem
	again   []lookedUp
	removed []removedItem
}

func (t *takenOver) took(what string) {
	if !slices.Contains(t.what, what) {
		t.what = append(t.what, what)
	}
}

// lookedUp is an item that is looked up again, and the source its event names.
type lookedUp struct {
	madeItem
	source string
}

// removedItem is an item that was removed, and its identity as it was.
type removedItem struct {
	madeItem
	identity store.Identity
}

var (
	// errRefused undoes what a refused hand-over wrote.
	errRefused = errors.New("refused")
	// errMeanwhile says that a title was moved or removed while it was read.
	errMeanwhile = errors.New("the title was changed meanwhile")
)

// contradicted says how the title at the body's path contradicts the hand-over:
// what that wrote is undone.
type contradicted struct{ why string }

func (c contradicted) Error() string { return c.why }

// ingestHeld answers an ingest of a path the catalog holds already: itemId,
// created false. A file that was gone is back. What the body names the title by
// takes the place of what the file's name gave it (takeOver). A body that
// contradicts what the title is by then changes nothing: that is said
// (notTakenOver) of a title a scan made, and refused (409) of one handed over
// before, naming no item, for the item is the one that plays the file. The
// answer names the series of an episode handed over by its series' identity
// (seriesId), the episodes its file covers besides it (covered) when the body
// says where its file ends, what was taken over (takenOver) and why something
// was not (notTakenOver). A title someone else is changing is 503: handed over
// again it goes through. It is called with no transaction open.
func (h *Handlers) ingestHeld(ctx context.Context, w http.ResponseWriter, req *ingestRequest, in identities, held string, v2 bool) {
	// The title's file, put back where it was, is gone no more.
	if err := h.d.Store.FileIsBack(ctx, held); err != nil {
		log.Printf("ingest: that the file of item %s is back is not kept, the next scan does: %v", held, err)
	}
	if !in.byIdentity() && req.EpisodeEnd == nil && req.Type != "episode" {
		if err := h.placeTakenAgain(ctx, req, held); err != nil {
			writeError(w, http.StatusInternalServerError, "ingest failed: "+err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"itemId": held, "created": false})
		return
	}
	var t *takenOver
	var ref *refusal
	var answer map[string]any
	var err error
	for range 3 {
		err = store.Again(func() error {
			return pgx.BeginFunc(ctx, h.d.Store.Pool(), func(tx pgx.Tx) (err error) {
				t = &takenOver{}
				if answer, ref, err = h.heldIn(ctx, tx, req, in, held, t, v2); err == nil && ref != nil {
					err = errRefused
				}
				return err
			})
		})
		if !errors.Is(err, errMeanwhile) {
			break
		}
	}
	switch {
	case ref != nil:
		writeJSON(w, ref.status, ref.body)
		return
	case errors.Is(err, errMeanwhile), errors.Is(err, store.ErrBusy):
		writeError(w, http.StatusServiceUnavailable, "the title of "+req.Path+" is being changed: hand it over again")
		return
	case library.StorageAway(err) != nil && libraryAway(w, "ingest: "+req.Path, err):
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, "ingest failed: "+err.Error())
		return
	}
	h.announce(context.WithoutCancel(ctx), t)
	if id, _ := answer["itemId"].(string); id != "" {
		held = id
	}
	if err := h.placeTakenAgain(ctx, req, held); err != nil {
		writeError(w, http.StatusInternalServerError, "ingest failed: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// placeTakenAgain gives the title held the place that was asked for its file,
// which would else stay promised beside what the title holds for its steps.
func (h *Handlers) placeTakenAgain(ctx context.Context, req *ingestRequest, held string) error {
	if !h.d.Cfg.Storages.Several() {
		return nil
	}
	size := req.SizeBytes
	if fi, err := storage.Stat(req.Path); err == nil && fi.Mode().IsRegular() {
		size = fi.Size()
	}
	if err := pgx.BeginFunc(ctx, h.d.Store.Pool(), func(tx pgx.Tx) error {
		return storageops.TakenAgain(ctx, tx, h.d.Cfg, held, req.Path, auth.Actor(ctx, ""), size)
	}); err != nil {
		return fmt.Errorf("its room could not be kept: %w", err)
	}
	return nil
}

// heldIn is ingestHeld in tx: the answer, or a refusal, with which nothing is to
// be written. found is the title the path was found to be before.
func (h *Handlers) heldIn(ctx context.Context, tx pgx.Tx, req *ingestRequest, in identities, found string, t *takenOver, v2 bool) (map[string]any, *refusal, error) {
	if err := lockIngest(ctx, tx, req.Path); err != nil {
		return nil, nil, err
	}
	held, err := titleAt(ctx, tx, req.Path, found, v2)
	if err != nil {
		return nil, nil, err
	}
	if held == "" {
		return nil, &refusal{status: http.StatusServiceUnavailable, body: map[string]any{"error": "the title of " + req.Path +
			" was removed while its file was handed over: hand it over again"}}, nil
	}
	ready, err := store.HandedOverReady(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	before := false // it was handed over before
	if ready {
		if err := tx.QueryRow(ctx, `SELECT handedover FROM com_nalet_katalog_items WHERE id = $1`, held).Scan(&before); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = errMeanwhile
			}
			return nil, nil, err
		}
	}
	// What contradicts the title is undone alone, and the answer is read of the
	// title as it stays.
	var ref *refusal
	var no contradicted
	err = pgx.BeginFunc(ctx, tx, func(tx pgx.Tx) error {
		if ready {
			if ref, err = h.takeOver(ctx, tx, req, in, held, t, v2); err != nil || ref != nil {
				return err
			}
		}
		known, err := store.IdentitiesOf(ctx, tx, []string{held})
		if err != nil {
			return err
		}
		if known[held].Type == "" {
			return errMeanwhile
		}
		why, err := contradiction(ctx, tx, req, in, held, known[held])
		if err == nil && why != "" {
			err = contradicted{why}
		}
		return err
	})
	switch {
	case ref != nil:
		// The item in the way is not named: whoever hands the file over would
		// delete it for that one, and the title held plays it.
		delete(ref.body, "itemId")
		return nil, ref, nil
	case errors.As(err, &no) && before:
		return nil, &refusal{status: http.StatusConflict, body: map[string]any{"error": no.why}}, nil
	case errors.As(err, &no):
		*t = takenOver{why: []string{no.why}}
	case err != nil:
		return nil, nil, err
	}
	known, err := store.IdentitiesOf(ctx, tx, []string{held})
	if err != nil {
		return nil, nil, err
	}
	cur := known[held]
	answer := map[string]any{"itemId": held, "created": false}
	if len(in.series) > 0 {
		answer["seriesId"] = cur.SeriesID
	}
	if req.EpisodeEnd != nil {
		covered, err := library.CoveredOf(ctx, tx, held)
		if err != nil {
			return nil, nil, err
		}
		ids := []string{}
		for _, c := range covered {
			ids = append(ids, c.ID)
		}
		answer["covered"] = ids
	}
	if len(t.what) > 0 {
		answer["takenOver"] = t.what
	}
	if len(t.why) > 0 {
		answer["notTakenOver"] = strings.Join(t.why, "; ")
	}
	return answer, nil, nil
}

// titleAt is the title whose file lies at path, "" when there is none. An
// original that moved there took its title along (ingestKnown), also a title
// whose playback row is not of that original: that is found.
func titleAt(ctx context.Context, tx pgx.Tx, path, found string, v2 bool) (string, error) {
	var id string
	err := tx.QueryRow(ctx, `SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1 ORDER BY id LIMIT 1`, path).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	if !v2 {
		return "", nil
	}
	src, err := library.SourceAt(ctx, tx, path)
	if err != nil || src == nil || src.ItemID != found {
		return "", err
	}
	return found, nil
}

// lockIngest holds, until tx ends, the path (which a scan, a replace and a
// deletion take too) and then every other ingest.
func lockIngest(ctx context.Context, tx pgx.Tx, path string) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_playbackassets:' || $1))`, path); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('com_nalet_katalog_ingest'))`)
	return err
}

// heldTitle is a title as a hand-over finds it: where its name, series and
// numbers come from, what a person or a record holds of it, and its ids.
type heldTitle struct {
	id, typ, parent, series  string
	season, episode          *int32
	namedBy, createdBy       string
	handed, locked, recorded bool
	described                bool // an admin describes it by hand
	kept                     bool // a person rated it, or set or locked some of its fields
	step                     string
	ids                      map[string]store.SetBy
}

// byName reports whether everything the title says of itself came from its
// file's name.
func (it heldTitle) byName() bool { return it.namedBy == store.ByFile && !it.locked && !it.described }

// readTitle reads the title id in q; nil when there is none.
func readTitle(ctx context.Context, q store.Querier, id string) (*heldTitle, error) {
	it := heldTitle{id: id}
	err := q.QueryRow(ctx, `SELECT lower(btrim(i.type)), COALESCE(i.parent_id, ''), COALESCE(`+store.SeriesOfSQL("p", "g")+`, ''),
			i.seasonnumber, i.episodenumber, COALESCE(i.namedby, ''), COALESCE(i.createdby, ''), i.handedover, i.metadatalocked,
			to_jsonb(i)->>'recordedat' IS NOT NULL,
			to_jsonb(i)->>'min_age_override' IS NOT NULL OR COALESCE(to_jsonb(i)->>'lockedfields', '[]') NOT IN ('[]', '{}', ''),
			COALESCE((SELECT s.status FROM com_nalet_katalog_itemprocessingsteps s WHERE s.item_id = i.id AND s.step = 'tmdb'), '')
		FROM com_nalet_katalog_items i
		LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
		LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
		WHERE i.id = $1`, id).Scan(&it.typ, &it.parent, &it.series, &it.season, &it.episode, &it.namedBy, &it.createdBy,
		&it.handed, &it.locked, &it.recorded, &it.kept, &it.step)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	hand, err := store.AnyHandFields(ctx, q, id)
	if err != nil {
		return nil, err
	}
	it.kept = it.kept || hand
	if it.described, err = store.DescribedByHand(ctx, q, id); err != nil {
		return nil, err
	}
	it.ids, err = store.ExternalIDsSetBy(ctx, q, id)
	return &it, err
}

// lockTitles holds the titles ids in tx, their lock against their records' and
// packages' writers first and then their rows, a series before its episodes;
// errMeanwhile when one is gone.
func lockTitles(ctx context.Context, tx pgx.Tx, ids ...string) error {
	ids = slices.DeleteFunc(ids, func(id string) bool { return id == "" })
	sort.Strings(ids)
	ids = slices.Compact(ids)
	for _, id := range ids {
		if err := library.LockItem(ctx, tx, id); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = ANY($1)
		ORDER BY CASE lower(btrim(type)) WHEN 'season' THEN 1 WHEN 'episode' THEN 2 ELSE 0 END, id FOR NO KEY UPDATE`, ids)
	if err == nil && int(tag.RowsAffected()) != len(ids) {
		err = errMeanwhile
	}
	return err
}

// takeOver gives the title held what the body names it by, in place of what its
// file's name gave it. What it may not change it leaves, for contradiction to
// tell.
func (h *Handlers) takeOver(ctx context.Context, tx pgx.Tx, req *ingestRequest, in identities, held string, t *takenOver, v2 bool) (*refusal, error) {
	it, err := readTitle(ctx, tx, held)
	if err != nil || it == nil || it.typ != req.Type {
		return nil, err
	}
	if it.typ == "episode" {
		return h.takeEpisode(ctx, tx, req, in, it, t, v2)
	}
	if it.typ != "movie" || len(in.own) == 0 {
		return nil, nil
	}
	if err := lockTitles(ctx, tx, held); err != nil {
		return nil, err
	}
	if it, err = readTitle(ctx, tx, held); err != nil || it == nil {
		return nil, err
	}
	found, err := store.ItemsByIdentity(ctx, tx, "movie", in.own)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(found, held) {
		if ref, err := heldMovie(ctx, tx, in.own); err != nil || ref != nil {
			return ref, err
		}
	}
	got, err := takeIDs(ctx, tx, it, in.own, t)
	if err != nil {
		return nil, err
	}
	if err := h.handed(ctx, tx, it, req, got, got.again, true, t); err != nil {
		return nil, err
	}
	return nil, nil
}

// idsTaken is what became of the ids a hand-over names a title by: whether any
// was taken (took), whether those the file's name matched went (dropped), and
// whether the title is to be looked up by them (again).
type idsTaken struct{ took, dropped, again bool }

// settled reports whether one of the ids is not from the file's name.
func settled(ids map[string]store.SetBy) bool {
	for _, v := range ids {
		if v.By != store.ByFile {
			return true
		}
	}
	return false
}

// shares reports whether the ids name one of those given, and whether they name
// another of a source given.
func shares(ids map[string]store.SetBy, given map[string]string) (one, other bool) {
	for src, id := range given {
		if have, ok := ids[src]; ok {
			one, other = one || have.ID == id, other || have.ID != id
		}
	}
	return one, other
}

// takeIDs gives the title it the ids given, each source to its id as the catalog
// keeps them. A title without ids gets them all. Ids that came from the file's
// name give way to them: all of them when none is confirmed, or its TMDB id is
// another, as they are another match's then. Ids of which one is not from the
// file's name stay as they are, but for those that are. A title described by
// hand gets none.
func takeIDs(ctx context.Context, tx pgx.Tx, it *heldTitle, given map[string]string, t *takenOver) (idsTaken, error) {
	var got idsTaken
	if len(given) == 0 {
		return got, nil
	}
	if it.described {
		t.why = append(t.why, fmt.Sprintf("%s %s is described by hand, and gets no ids", it.typ, it.id))
		return got, nil
	}
	given = copied(given)
	// An id a details file gave stands in the way of a hand-over's id of its own
	// source alone (change L.C11): the others it names are taken beside it.
	held := maps.Clone(it.ids)
	maps.DeleteFunc(held, func(src string, v store.SetBy) bool {
		return (v.By == store.ByDetails || v.By == store.ByDetailsUnknown) && given[src] == ""
	})
	one, _ := shares(held, given)
	if settled(held) {
		missing := false
		for src, id := range given {
			have, ok := held[src]
			if ok && have.ID != id && have.By != store.ByFile {
				// Either contradiction refuses the hand-over for it, or the
				// answer says it.
				t.why = append(t.why, fmt.Sprintf("%s %s has another %s id, %s, and its ids stay", it.typ, it.id, src, have.ID))
				return got, nil
			}
			missing = missing || !ok
		}
		if !one {
			t.why = append(t.why, fmt.Sprintf("%s %s has ids already, none of a source the hand-over names, and they stay", it.typ, it.id))
			return got, nil
		}
		if mine := slices.ContainsFunc(keys(held), func(src string) bool { return held[src].By == store.ByFile }); !mine {
			if missing {
				t.why = append(t.why, fmt.Sprintf("%s %s has its ids already, and gets no more", it.typ, it.id))
			}
			return got, nil
		}
	}
	tmdb, hadTMDB := held["tmdb"]
	got.dropped = len(held) > 0 && (!one || hadTMDB && given["tmdb"] != "" && tmdb.ID != given["tmdb"])
	got.again = len(held) == 0 || got.dropped || !hadTMDB && given["tmdb"] != ""
	if got.dropped {
		if err := store.DropFileMatch(ctx, tx, it.id); err != nil {
			return got, err
		}
	}
	for src, id := range given {
		if have := it.ids[src]; have.ID != id {
			got.took = true
		} else if have.By != store.ByFile {
			delete(given, src) // it is said already, by someone who counts for as much
		}
	}
	if got.took {
		t.took("ids")
	}
	return got, store.HandExternalIDs(ctx, tx, it.id, given)
}

func keys(m map[string]store.SetBy) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// handed finishes the title it, whose ids or place were taken over as got says:
// its texts are the body's while they came from the file's name and no match
// that stands gave it others; it is not of its file's name any more; and when it
// is to be looked up by its new identity (again), it waits for that. own says
// that it is the title the body is of, whose sort title, description and lock
// are its alone, and not its series nor an episode its file covers. What a
// details file beside it gives stays, unless the body locks the title: it comes
// before a name and a match. A field an admin set by hand stays in any case.
// The age rating of an old match goes at once, whoever set the texts: until the
// title is rated again no one held to an age is served it, and what a person
// rated it (min_age_override) stays.
func (h *Handlers) handed(ctx context.Context, tx pgx.Tx, it *heldTitle, req *ingestRequest, got idsTaken, again, own bool, t *takenOver) error {
	if got.dropped {
		if err := h.d.Store.DropRating(ctx, tx, it.id); err != nil {
			return err
		}
	}
	unmatched := it.step != processing.StatusDone && it.step != processing.StatusInProgress
	lock := own && req.MetadataLocked != nil && *req.MetadataLocked
	if it.byName() && (again || unmatched || lock) {
		sortTitle := req.Title
		var description *string
		if it.typ == "series" {
			sortTitle = strings.ToLower(req.Title)
		}
		if own {
			description = req.Description
			if req.SortTitle != nil {
				sortTitle = *req.SortTitle
			}
		}
		// What an old match said goes with it.
		wrong := got.dropped || lock
		file, err := h.fileGives(ctx, tx, it.id)
		if err != nil {
			return err
		}
		if lock {
			file = nil
		}
		hand := map[string]bool{}
		if ready, err := h.d.Store.SidecarFilesReady(ctx, tx); err != nil {
			return err
		} else if ready {
			if hand, err = h.d.Store.HandFieldsOf(ctx, tx, it.id); err != nil {
				return err
			}
		}
		keeps := maps.Clone(hand) // the fields the title keeps, an admin's and its file's
		maps.Copy(keeps, file)
		if keeps[details.Title] { // its sort title goes with it, as at a refresh
			keeps[store.HandSortTitle] = true
		}
		if err := h.d.Store.NameApart(ctx, tx, it.id, req.Title, sortTitle, req.Year, wrong); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET
				title = CASE WHEN $8 THEN title ELSE $2 END, sorttitle = CASE WHEN $12 THEN sorttitle ELSE $3 END,
				year = CASE WHEN $9 THEN year WHEN $6 THEN $4 ELSE COALESCE($4, year) END,
				description = CASE WHEN $10 THEN description WHEN $6 THEN $5 ELSE COALESCE($5, description) END,
				rating = CASE WHEN $6 AND NOT $11 THEN NULL ELSE rating END,
				tagline = CASE WHEN $6 AND NOT $13 THEN NULL ELSE tagline END,
				metadatalocked = metadatalocked OR $7, modifiedat = now()
			WHERE id = $1`, it.id, req.Title, sortTitle, req.Year, description, wrong, lock,
			keeps[details.Title], keeps[details.Year], keeps[details.Description], keeps[details.Rating],
			keeps[store.HandSortTitle], keeps[store.FieldTagline]); err != nil {
			return err
		}
		// They are no match's: an enrichment that finds the title replaces them.
		given := map[string]bool{details.Title: true, store.HandSortTitle: true, details.Year: req.Year != nil,
			details.Description: description != nil}
		if err := h.d.Store.NoteHandedOver(ctx, tx, it.id, given, keeps); err != nil {
			return err
		}
		t.took("texts")
		if by := slices.DeleteFunc(slices.Sorted(maps.Keys(hand)), func(f string) bool {
			return !given[f] && f != store.FieldTagline
		}); len(by) > 0 {
			t.why = append(t.why, fmt.Sprintf("of %s %s these were set by hand, and stay: %s", it.typ, it.id, strings.Join(by, ", ")))
		}
		if len(file) > 0 {
			t.why = append(t.why, fmt.Sprintf("the details file of %s %s gives its %s, which stays", it.typ, it.id,
				strings.Join(slices.Sorted(maps.Keys(file)), ", ")))
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET handedover = handedover OR type <> 'series',
			namedby = CASE WHEN namedby = 'file' THEN 'handover' ELSE namedby END,
			modifiedat = CASE WHEN $2 THEN now() ELSE modifiedat END
		WHERE id = $1`, it.id, again || got.took); err != nil {
		return err
	}
	if !again {
		return nil
	}
	switch {
	case it.locked:
		t.why = append(t.why, fmt.Sprintf("the texts of %s %s are locked, and stay", it.typ, it.id))
		return nil
	case it.namedBy == store.ByPerson:
		t.why = append(t.why, fmt.Sprintf("the texts of %s %s were changed by hand, and stay", it.typ, it.id))
		return nil
	}
	return lookAgain(ctx, tx, madeItem{it.id, it.typ}, it.step, got.dropped, t)
}

// fileGives are the fields the details files beside the title id give it. With
// scan.sidecars off they give none, and are read again once it is on.
func (h *Handlers) fileGives(ctx context.Context, tx pgx.Tx, id string) (map[string]bool, error) {
	st := h.d.Store
	if ready, err := st.SidecarFilesReady(ctx, tx); err != nil || !ready {
		return nil, err
	}
	on, err := library.ScanSidecars(ctx, tx)
	if err != nil {
		return nil, err
	}
	if !on {
		return nil, st.ReadSidecarsAgain(ctx, tx, id)
	}
	files, err := st.SidecarFilesOf(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	return store.DetailsGive(files).Fields(), nil
}

// lookAgain has the item m, whose TMDB step says step, looked up again by the
// identity it has now, replacing what an old match left of it (replace). A step
// that ended waits again, sent now, so that a lost event is sent again; one that
// failed is retried by it, and its run goes on once it is through.
func lookAgain(ctx context.Context, tx pgx.Tx, m madeItem, step string, replace bool, t *takenOver) error {
	source := sourceHandOver
	if step == processing.StatusFailed {
		source = "retry"
	}
	t.again = append(t.again, lookedUp{m, source})
	if replace {
		if _, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET rematch = true WHERE id = $1`, m.id); err != nil {
			return err
		}
	}
	_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_itemprocessingsteps SET status = 'pending', startedat = NULL, finishedat = NULL,
			error = NULL, failures = 0, nextretryat = NULL, dispatchedat = now(), modifiedat = now()
		WHERE item_id = $1 AND step = 'tmdb' AND status IN ('done', 'skipped', 'failed')`, m.id)
	return err
}

// place is where a hand-over puts an episode: under parent, in series, which it
// made (made) or the episode is in already (stays).
type place struct {
	series, parent string
	made, stays    bool
	// reidentify says that the series it stays in takes the ids handed over.
	reidentify bool
	// beside says that it gets them beside its own: a match of its name that
	// they do not contradict, and that other files share.
	beside bool
}

// takeEpisode is takeOver of an episode.
func (h *Handlers) takeEpisode(ctx context.Context, tx pgx.Tx, req *ingestRequest, in identities, it *heldTitle, t *takenOver, v2 bool) (*refusal, error) {
	within := ""
	if len(in.series) > 0 {
		folder, _, err := h.folderNow(ctx, tx, req.Path, v2)
		if err != nil {
			return nil, err
		}
		if folder != nil {
			within = folder.LibraryID
		}
	}
	var there []string // the series that has the identity
	if len(in.series) > 0 {
		var err error
		if there, err = store.ItemsByIdentityIn(ctx, tx, "series", in.series, within); err != nil {
			return nil, err
		}
	}
	covered, err := library.CoveredOf(ctx, tx, it.id)
	if err != nil {
		return nil, err
	}
	lock := []string{it.id, it.series, it.parent}
	if len(there) > 0 {
		lock = append(lock, there[0])
	}
	for _, c := range covered {
		lock = append(lock, c.ID)
	}
	if err := lockTitles(ctx, tx, lock...); err != nil {
		return nil, err
	}
	was := it
	if it, err = readTitle(ctx, tx, it.id); err != nil {
		return nil, err
	}
	if it == nil || it.parent != was.parent || it.series != was.series {
		return nil, errMeanwhile
	}
	// With the episode held, no scan links another.
	if covered, err = library.CoveredOf(ctx, tx, it.id); err != nil {
		return nil, err
	}
	var from *heldTitle // the series the episode is in
	if it.series != "" {
		if from, err = readTitle(ctx, tx, it.series); err != nil {
			return nil, err
		}
	}
	to, err := placeOf(ctx, tx, req, in, it, from, there)
	if err != nil {
		if errors.Is(err, library.ErrNoItem) {
			return &refusal{status: http.StatusBadRequest, body: map[string]any{"error": "parentId " + *req.ParentID +
				" is no item of the catalog"}}, nil
		}
		return nil, err
	}
	renumbered := !sameNumber(it.season, req.SeasonNumber) || !sameNumber(it.episode, req.EpisodeNumber)
	if !to.stays || renumbered {
		switch {
		case it.namedBy != store.ByFile || it.locked:
			if len(in.series) == 0 {
				t.why = append(t.why, fmt.Sprintf("episode %s has its series and numbers from elsewhere than its file's name, and keeps them", it.id))
			}
			return nil, nil // contradiction says so of an identity
		case it.recorded && !to.stays:
			// Its number may change, its series may not.
			return nil, contradicted{fmt.Sprintf("%s is item %s, which is recorded in the library as %s of series %s, by its file's name: a recorded item keeps its series",
				req.Path, it.id, episodeCode(it.season, it.episode), it.series)}
		}
		if len(in.series) > 0 && to.series != "" {
			if ref, err := heldEpisode(ctx, tx, to.series, *req.SeasonNumber, *req.EpisodeNumber, it.id); err != nil || ref != nil {
				return ref, err
			}
		}
	}

	var ofSeries idsTaken
	switch {
	case to.stays && to.reidentify:
		if ofSeries, err = takeIDs(ctx, tx, from, in.series, t); err != nil {
			return nil, err
		}
		if ofSeries.took {
			if err := h.handed(ctx, tx, from, req, ofSeries, ofSeries.again, false, t); err != nil {
				return nil, err
			}
		}
	case to.beside:
		if err := store.HandExternalIDs(ctx, tx, from.id, in.series); err != nil {
			return nil, err
		}
		t.took("ids")
	case to.made:
		if within == "" && it.series != "" {
			// It goes where the series it takes the place of is.
			if err := tx.QueryRow(ctx, `SELECT COALESCE(library_id, '') FROM com_nalet_katalog_items WHERE id = $1`, it.series).
				Scan(&within); err != nil {
				return nil, err
			}
		}
		if to.series, err = makeSeriesOf(ctx, tx, req, in, within); err != nil {
			return nil, err
		}
		if err := store.OnStorageOf(ctx, tx, it.id, to.series); err != nil {
			return nil, err
		}
		to.parent = to.series
		t.made = append(t.made, madeItem{to.series, "series"})
	}

	moved := !to.stays || renumbered
	left := []string{}
	if moved {
		if left, err = moveEpisode(ctx, tx, req, it, to, covered); err != nil {
			return nil, err
		}
		if !to.stays {
			t.took("series")
		}
		if renumbered {
			t.took("numbers")
		}
	}
	if err := coverAsHanded(ctx, tx, req, it, to, covered, moved, t); err != nil {
		return nil, err
	}

	own, err := takeIDs(ctx, tx, it, episodeIDsOf(in.own), t)
	if err != nil {
		return nil, err
	}
	// Its texts are its number's in its series: another of either is another
	// match.
	match := idsTaken{took: own.took || moved, dropped: moved || ofSeries.dropped}
	again := moved || ofSeries.again
	if err := h.handed(ctx, tx, it, req, match, again, true, t); err != nil {
		return nil, err
	}
	now, err := library.CoveredOf(ctx, tx, it.id)
	if err != nil {
		return nil, err
	}
	for _, c := range now {
		// One it covers from now on is what it was, and one made for it is new.
		if !slices.ContainsFunc(covered, func(was library.CoveredEpisode) bool { return was.ID == c.ID }) {
			continue
		}
		e, err := readTitle(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		if e.namedBy == store.ByFile {
			if err := h.handed(ctx, tx, e, req, match, again, false, t); err != nil {
				return nil, err
			}
		}
	}
	if from != nil && !to.stays {
		if err := removeEmptied(ctx, tx, from, left, t); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func copied(ids map[string]string) map[string]string {
	out := make(map[string]string, len(ids))
	for k, v := range ids {
		out[k] = v
	}
	return out
}

// placeOf is where the body puts the episode it, which is in the series from
// (nil: in none): there are the series that have the identity it names.
func placeOf(ctx context.Context, tx pgx.Tx, req *ingestRequest, in identities, it, from *heldTitle, there []string) (place, error) {
	stays := place{series: it.series, parent: it.parent, stays: true}
	switch {
	case len(in.series) == 0:
		if it.namedBy != store.ByFile || *req.ParentID == it.parent {
			return stays, nil
		}
		series, err := library.ParentSeries(ctx, tx, *req.ParentID)
		if err != nil || series == it.series {
			return stays, err
		}
		return place{series: series, parent: *req.ParentID}, nil
	case from == nil && len(there) == 0:
		return place{made: true}, nil
	case from != nil && slices.Contains(there, from.id):
		if from.id != there[0] && from.byName() && !settled(from.ids) && it.byName() {
			// The scan made the show a second time: it is one from now on.
			return place{series: there[0], parent: there[0]}, nil
		}
		stays.reidentify = !settled(from.ids)
		return stays, nil
	case len(there) > 0:
		return place{series: there[0], parent: there[0]}, nil
	}
	_, other := shares(from.ids, in.series)
	alone := false
	if !settled(from.ids) && from.byName() {
		var err error
		if alone, err = ofOneFile(ctx, tx, from.id, it.id); err != nil {
			return stays, err
		}
	}
	switch {
	case len(from.ids) == 0, alone:
		stays.reidentify = true
		return stays, nil
	case other:
		return place{made: true}, nil
	case !settled(from.ids):
		stays.beside = true
	}
	return stays, nil
}

// ofOneFile reports whether the series holds nothing but the episode id and
// those its file covers.
func ofOneFile(ctx context.Context, q store.Querier, series, id string) (bool, error) {
	var others int
	err := q.QueryRow(ctx, `SELECT count(*) FROM com_nalet_katalog_items i
		WHERE i.id IN (`+store.RemovedWithSQL("$1")+`) AND i.id <> $2 AND (to_jsonb(i)->>'coveredby') IS DISTINCT FROM $2`,
		series, id).Scan(&others)
	return others == 0, err
}

// makeSeriesOf makes the series the body names by its identity, in the library
// within ("": the catalog places it).
func makeSeriesOf(ctx context.Context, tx pgx.Tx, req *ingestRequest, in identities, within string) (string, error) {
	series, err := store.MakeSeriesIn(ctx, tx, req.Title, req.Year, nil, within)
	if err != nil {
		return "", fmt.Errorf("its series could not be made: %w", err)
	}
	if err := handedIDs(ctx, tx, series, in.series); err != nil {
		return "", fmt.Errorf("its series' ids could not be kept: %w", err)
	}
	return series, store.NamedBy(ctx, tx, store.ByHandOver, series)
}

// handedIDs gives a title an ingest made the ids it was handed over with.
func handedIDs(ctx context.Context, tx pgx.Tx, id string, ids map[string]string) error {
	if ok, err := store.HandedOverReady(ctx, tx); err != nil {
		return err
	} else if ok {
		return store.HandExternalIDs(ctx, tx, id, ids)
	}
	return store.AddExternalIDs(ctx, tx, id, ids)
}

// moveEpisode puts the episode it where to says, by the body's numbers, and with
// it the episodes made for its file to cover, as many after it as they were. One
// of these whose number the series has already, or that is not the scan's own, is
// left where it is, covered no more; it answers those. Within its series an
// episode keeps its parent, and a recorded one is numbered anew too.
func moveEpisode(ctx context.Context, tx pgx.Tx, req *ingestRequest, it *heldTitle, to place, covered []library.CoveredEpisode) ([]string, error) {
	put := func(e *heldTitle, season, episode int32) error {
		parent := to.parent
		if to.stays {
			parent = e.parent
		}
		_, err := tx.Exec(ctx, `UPDATE com_nalet_katalog_items SET parent_id = NULLIF($2, ''), seasonnumber = $3, episodenumber = $4,
				modifiedat = now()
			WHERE id = $1`, e.id, parent, season, episode)
		return err
	}
	if err := put(it, *req.SeasonNumber, *req.EpisodeNumber); err != nil {
		return nil, err
	}
	left := []string{}
	for _, c := range covered {
		e, err := readTitle(ctx, tx, c.ID)
		if err != nil {
			return nil, err
		}
		goes := e.namedBy == store.ByFile && !e.locked && (!e.recorded || to.stays) && it.episode != nil && c.Episode != nil
		n := int32(0)
		if goes {
			n = *req.EpisodeNumber + *c.Episode - *it.episode
			has, err := library.EpisodesNumbered(ctx, tx, to.series, *req.SeasonNumber, n, c.ID)
			if err != nil {
				return nil, err
			}
			goes = !slices.ContainsFunc(has, func(o library.Numbered) bool { return o.By == nil || *o.By != it.id })
		}
		if goes {
			err = put(e, *req.SeasonNumber, n)
		} else {
			left = append(left, c.ID)
			_, err = library.Unlink(ctx, tx, []string{c.ID}, "covers it no more: it was handed over as another episode")
		}
		if err != nil {
			return nil, err
		}
	}
	return left, nil
}

// coverAsHanded has the file of the episode it cover what the body says it does
// (episodeEnd), and of an episode that moved without that, as many as before. An
// episode whose file was handed over already keeps what it covers.
func coverAsHanded(ctx context.Context, tx pgx.Tx, req *ingestRequest, it *heldTitle, to place, was []library.CoveredEpisode, moved bool, t *takenOver) error {
	first, last := *req.EpisodeNumber, *req.EpisodeNumber
	switch {
	case it.handed || it.namedBy == "":
		return nil
	case req.EpisodeEnd != nil:
		last = *req.EpisodeEnd
	case !moved || len(was) == 0 || it.episode == nil:
		return nil
	default:
		for _, c := range was {
			if c.Episode != nil {
				last = max(last, first+*c.Episode-*it.episode)
			}
		}
	}
	covered, err := library.CoveredOf(ctx, tx, it.id)
	if err != nil {
		return err
	}
	var gone []string
	for _, c := range covered {
		if c.Season == nil || c.Episode == nil || *c.Season != *req.SeasonNumber || *c.Episode <= first || *c.Episode > last {
			gone = append(gone, c.ID)
		}
	}
	if _, err := library.Unlink(ctx, tx, gone, "covers it no more: it was handed over without it"); err != nil {
		return err
	}
	if to.series == "" {
		return nil
	}
	parent := to.parent
	now, made, err := coverIn(ctx, tx, it.id, to.series, parent, *req.SeasonNumber, first, last, req.Title, req.Year)
	if err != nil {
		return fmt.Errorf("the episodes its file covers could not be linked: %w", err)
	}
	for _, id := range made {
		t.made = append(t.made, madeItem{id, "episode"})
	}
	if len(gone) > 0 || len(now) != len(covered) || len(made) > 0 {
		t.took("covered")
	}
	return nil
}

// removeEmptied removes the series from, which its last episode left, and the
// episodes the scan made in it for that episode's file alone (left): when the
// scan made it and nothing of it is anyone else's. A series that is kept is said.
func removeEmptied(ctx context.Context, tx pgx.Tx, from *heldTitle, left []string, t *takenOver) error {
	var others int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM com_nalet_katalog_items i WHERE i.id IN (`+store.RemovedWithSQL("$1")+`)
		AND NOT (i.id = ANY($2) AND i.type = 'episode' AND i.namedby = 'file' AND NOT i.metadatalocked
			AND to_jsonb(i)->>'recordedat' IS NULL AND to_jsonb(i)->>'coveredby' IS NULL
			AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_playbackassets a WHERE a.item_id = i.id))`,
		from.id, left).Scan(&others); err != nil {
		return err
	}
	if others > 0 {
		log.Printf("ingest: the series %s, which an episode left, stays: %d of its others are not the scan's alone", from.id, others)
		return nil
	}
	hand, err := store.AnyHandFields(ctx, tx, left...)
	if err != nil {
		return err
	}
	keep := ""
	switch {
	case hand:
		keep = "an episode of it was changed by hand"
	case !from.byName():
		keep = "it is not of the file's name alone"
	case from.kept:
		keep = "it was changed by hand"
	case from.recorded:
		keep = "it is recorded in the library"
	case settled(from.ids):
		keep = "its ids are not of the file's name alone"
	}
	for _, table := range []string{"com_nalet_katalog_itemextras", "com_nalet_katalog_collectionitems"} {
		if keep != "" {
			break
		}
		if n, err := rowsOf(ctx, tx, table, from.id); err != nil {
			return err
		} else if n > 0 {
			keep = map[string]string{"com_nalet_katalog_itemextras": "it has extras",
				"com_nalet_katalog_collectionitems": "it is in a collection"}[table]
		}
	}
	if keep != "" {
		t.why = append(t.why, fmt.Sprintf("the series %s, which is empty now, stays: %s", from.id, keep))
		return nil
	}
	gone := append([]string{from.id}, left...)
	known, err := store.IdentitiesOf(ctx, tx, gone)
	if err != nil {
		return err
	}
	if _, _, err := store.DeleteItemsIn(ctx, tx, gone, store.Deletion{By: handedBy,
		Reason: "a scan made it by a file's name, and its last episode was handed over as another series'"}); err != nil {
		return err
	}
	for _, id := range gone {
		t.removed = append(t.removed, removedItem{madeItem{id, known[id].Type}, known[id]})
	}
	return nil
}

// rowsOf counts the rows the item id has in table, none where there is no such
// table.
func rowsOf(ctx context.Context, tx pgx.Tx, table, id string) (n int, err error) {
	var there bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&there); err != nil || !there {
		return 0, err
	}
	err = tx.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE item_id = $1`, id).Scan(&n)
	return n, err
}

// announce tells of what a hand-over did, once it is committed: what it made
// enters the pipeline, what it gave another identity is looked up again, and
// what it removed is gone.
func (h *Handlers) announce(ctx context.Context, t *takenOver) {
	if len(t.made) > 0 {
		h.discovered(ctx, t.made)
	}
	if !h.d.Events.Enabled() {
		return
	}
	for _, m := range t.again {
		ev := events.NewItemEvent(m.id)
		ev.Type, ev.Step, ev.Source = m.typ, "tmdb", m.source
		ev.Identity = h.d.Store.EventIdentity(ctx, m.id)
		h.d.Events.EmitItem(ctx, events.TopicDiscovered, ev)
	}
	for _, m := range t.removed {
		ev := events.NewItemEvent(m.id)
		ev.Type, ev.Status, ev.Source, ev.Identity = m.typ, "removed", "katalog-manager", m.identity.Event()
		h.d.Events.EmitItem(ctx, events.TopicRemoved, ev)
	}
}
