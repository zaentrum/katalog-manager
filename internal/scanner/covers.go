package scanner

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/zaentrum/katalog-manager/internal/library"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/processing"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// One file of several episodes (library/covers.go): a file whose name numbers
// a range (S05E15-E16) is taken in for its first episode, its holder, as any
// episode's file is, and each other episode of the range, of the holder's
// series and season, is linked to it once the walk has taken every file in
// (an episode's own file may be walked after the file that covers it): the
// catalog's episode of that number, or, when it has none, one the scan makes
// as it makes any episode (its scan step done, its discovered event sent, so
// that the enricher reads its texts and images). Its steps of a file do not
// apply. An episode of that number with a file of its own (a playback row but
// a trailer's: its original, its package) is left alone, its own file wins,
// and one another file covers already stays that file's: the scan's report
// says so. An episode the file covered that its name covers no more is
// unlinked. A file the scan took in before it read its name's numbers
// (S01E01E02 was none to it) gets them. Without migration 045 a file covers
// its first episode alone, said once in the log.

// covering is a file of the walk that covers episodes besides its first, or
// did: its holder, its place, the holder's parent and numbers, how many more
// episodes its name numbers, the title and year its name gives, and whether
// the holder was handed over.
type covering struct {
	handed               bool
	holder, path, parent string
	season, episode      int32
	span                 int
	title                string
	year                 *int32
}

// coverEpisodes notes, for the walk to link once it is through
// (linkCovered), the episodes the file at path of the episode holder covers
// besides it, as its name's token tok numbers them (numbered: the name has
// one), and those it covered and covers no more.
func (s *Scanner) coverEpisodes(ctx context.Context, xs *walkState, holder, path string, tok episodeToken, numbered bool,
	title string, year *int32) {
	span := 0
	if numbered {
		span = tok.last - tok.first
	}
	if !xs.covers {
		if span > 0 && !xs.coversSaid {
			logf("scanner: migration 045 (db/migrations/045_multi_episode_files.sql) is not applied: %s covers episodes "+
				"%d to %d of its season, and is the first one's alone, as every file of several episodes is until it is",
				path, tok.first, tok.last)
			xs.coversSaid = true
		}
		return
	}
	pool := s.st.Pool()
	var typ string
	var parent *string
	var season, episode *int32
	var did, handed bool
	if err := pool.QueryRow(ctx, `SELECT i.type, i.parent_id, i.seasonnumber, i.episodenumber,
			EXISTS (SELECT 1 FROM com_nalet_katalog_items c WHERE c.coveredby = i.id),
			COALESCE((to_jsonb(i)->>'handedover')::boolean, false)
		FROM com_nalet_katalog_items i WHERE i.id = $1`, holder).Scan(&typ, &parent, &season, &episode, &did, &handed); err != nil {
		logf("scanner: the episodes %s covers could not be read: %v", path, err)
		return
	}
	// What a hand-over said the file covers is not for its name to change.
	if typ != "episode" || (span == 0 && !did) || (handed && did) {
		return
	}
	if numbered && (season == nil || episode == nil) {
		if err := pool.QueryRow(ctx, `UPDATE com_nalet_katalog_items SET seasonnumber = COALESCE(seasonnumber, $2),
				episodenumber = COALESCE(episodenumber, $3) WHERE id = $1 RETURNING seasonnumber, episodenumber`,
			holder, tok.season, tok.first).Scan(&season, &episode); err != nil {
			logf("scanner: episode %s could not be numbered as the name of %s numbers it: %v", holder, path, err)
			return
		}
	}
	c := covering{holder: holder, path: path, span: span, title: title, year: year, handed: handed}
	if parent == nil || season == nil || episode == nil {
		if span > 0 {
			logf("scanner: %s covers episodes %d to %d, and episode %s has no series or numbers to find them by", path,
				tok.first, tok.last, holder)
		}
		c.span = 0
	} else {
		c.parent, c.season, c.episode = *parent, *season, *episode
	}
	xs.covering = append(xs.covering, c)
}

// linkCovered links the episodes the files the walk noted cover
// (coverEpisodes), once every file of the walk is in, and unlinks those they
// cover no more.
func (s *Scanner) linkCovered(ctx context.Context, xs *walkState, res *scanResult) {
	for _, c := range xs.covering {
		s.linkCovering(ctx, res, c)
	}
}

// linkCovering links the episodes the file of c covers besides its holder,
// counted from the holder's own number (an episode an admin renumbered covers
// the episodes after its number), and unlinks those it covered and covers no
// more.
func (s *Scanner) linkCovering(ctx context.Context, res *scanResult, c covering) {
	pool := s.st.Pool()
	if ok, err := c.stands(ctx, pool, ""); err != nil || !ok {
		logf("scanner: %s was given another place since the scan met it, and the next scan links what it covers (%v)", c.path, err)
		return
	}
	want := map[int32]bool{}
	for n := 1; n <= c.span; n++ {
		want[c.episode+int32(n)] = true
	}
	covered, err := library.CoveredOf(ctx, pool, c.holder)
	if err != nil {
		logf("scanner: the episodes %s covers could not be read: %v", c.path, err)
		return
	}
	var gone []string
	for _, e := range covered {
		if e.Season == nil || e.Episode == nil || *e.Season != c.season || !want[*e.Episode] {
			gone = append(gone, e.ID)
		}
	}
	if len(gone) > 0 {
		if err := s.inPlace(ctx, c, func(tx pgx.Tx) error {
			_, err := library.Unlink(ctx, tx, gone, "covers it no more: its name numbers it no more")
			return err
		}); err != nil {
			logf("scanner: the episodes %s covers no more could not be unlinked: %v", c.path, err)
		} else {
			logf("scanner: %s covers episodes %s no more", c.path, strings.Join(gone, ", "))
		}
	}
	if len(want) == 0 {
		return
	}
	series, err := library.ParentSeries(ctx, pool, c.parent)
	if err != nil {
		logf("scanner: the series of episode %s could not be read: %v", c.holder, err)
		return
	}
	for n := c.episode + 1; n <= c.episode+int32(c.span); n++ {
		s.coverEpisode(ctx, res, c, series, n)
	}
}

// errMovedOn says that the holder has another place than the scan met it in.
var errMovedOn = errors.New("it was given another place since the scan met it")

// stands reports whether the holder is still where the walk met it: under the
// same parent, by the same numbers, and not handed over since. With a lock
// (FOR NO KEY UPDATE) it stays there until q ends; its parent is locked before
// it, as whoever moves it does.
func (c covering) stands(ctx context.Context, q library.Querier, lock string) (bool, error) {
	if lock != "" {
		if _, err := q.Exec(ctx, `SELECT 1 FROM com_nalet_katalog_items WHERE id = $1 `+lock, c.parent); err != nil {
			return false, err
		}
	}
	var ok bool
	err := q.QueryRow(ctx, `SELECT ($2 = '' OR i.parent_id = $2 AND i.seasonnumber = $3 AND i.episodenumber = $4)
			AND COALESCE((to_jsonb(i)->>'handedover')::boolean, false) = $5
		FROM com_nalet_katalog_items i WHERE i.id = $1 `+lock, c.holder, c.parent, c.season, c.episode, c.handed).Scan(&ok)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return ok, err
}

// inPlace runs do in a transaction that holds the holder where the walk met it;
// errMovedOn when it is not there any more.
func (s *Scanner) inPlace(ctx context.Context, c covering, do func(tx pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.st.Pool(), func(tx pgx.Tx) error {
		if ok, err := c.stands(ctx, tx, "FOR NO KEY UPDATE"); err != nil {
			return err
		} else if !ok {
			return errMovedOn
		}
		return do(tx)
	})
}

// coverEpisode links episode n of the series, in the holder's season, to the
// file of c (see coverEpisodes), making it under the holder's parent when the
// catalog has none.
func (s *Scanner) coverEpisode(ctx context.Context, res *scanResult, c covering, series string, n int32) {
	holder, path, parent, season, title, year := c.holder, c.path, c.parent, c.season, c.title, c.year
	pool := s.st.Pool()
	code := fmt.Sprintf("S%02dE%02d", season, n)
	eps, err := library.EpisodesNumbered(ctx, pool, series, season, n, holder)
	if err != nil {
		logf("scanner: episode %s of the series of %s could not be read: %v", code, path, err)
		return
	}
	if len(eps) == 0 {
		// The catalog has no episode of that number: the scan makes it, as it
		// makes any episode, linked to its file from the start. Under a lock on its
		// number, and looked for again first: of two scans at once one makes it.
		var id string
		if err := s.inPlace(ctx, c, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('katalog-episode/' || current_schema() || '/' || $1::text || '/' || $2::int || '/' || $3::int))`,
				series, season, n); err != nil {
				return err
			}
			var err error
			if eps, err = library.EpisodesNumbered(ctx, tx, series, season, n, holder); err != nil || len(eps) > 0 {
				return err
			}
			if err := tx.QueryRow(ctx, `INSERT INTO com_nalet_katalog_items
					(id, type, title, sorttitle, year, parent_id, seasonnumber, episodenumber, createdby, createdat, modifiedat)
				VALUES (gen_random_uuid()::varchar, 'episode', $1, $2, $3, $4, $5, $6, '`+createdByScanner+`', now(), now())
				RETURNING id`, title, strings.ToLower(title), year, parent, season, n).Scan(&id); err != nil {
				return err
			}
			if err := store.NamedBy(ctx, tx, store.ByFile, id); err != nil {
				return err
			}
			_, err = library.Link(ctx, tx, holder, id)
			return err
		}); err != nil {
			logf("scanner: episode %s, which %s covers, could not be made: %v", code, path, err)
			return
		}
		if id != "" {
			res.itemsInserted++
			_ = s.steps.Upsert(ctx, id, "scan", processing.StatusDone, nil, nil)
			s.discovered(ctx, id, "episode")
			logf("scanner: %s covers episode %s too, made for it (item %s)", path, code, id)
			return
		}
	}
	for _, e := range eps {
		if !e.OwnFile {
			continue
		}
		if e.By != nil && *e.By == holder {
			if _, err := library.Unlink(ctx, pool, []string{e.ID}, "covers it no more: it has a file of its own, which wins"); err != nil {
				logf("scanner: episode %s could not be unlinked from %s: %v", e.ID, path, err)
			}
		}
		id := e.ID
		res.note(model.ScanNote{Kind: model.ScanNoteNotLinked, Path: path, ItemID: &id,
			Reason: fmt.Sprintf("%s has a file of its own, which wins: the file of episode %s does not cover it", code, holder)})
		why := fmt.Sprintf("Episode %d has a file of its own, so this file was not linked to it.", n)
		res.lists(ctx, path, model.ScanPassed, model.ScanNoteNotLinked, &id, &why)
		return
	}
	e := eps[0]
	if e.By != nil && *e.By != holder {
		id := e.ID
		res.note(model.ScanNote{Kind: model.ScanNoteNotLinked, Path: path, ItemID: &id,
			Reason: fmt.Sprintf("%s is covered by the file of episode %s already", code, *e.By)})
		why := fmt.Sprintf("Another file covers episode %d already.", n)
		res.lists(ctx, path, model.ScanPassed, model.ScanNoteNotLinked, &id, &why)
		return
	}
	linked := false
	if err := s.inPlace(ctx, c, func(tx pgx.Tx) (err error) {
		linked, err = library.Link(ctx, tx, holder, e.ID)
		return err
	}); err != nil {
		logf("scanner: episode %s could not be linked to %s: %v", e.ID, path, err)
	} else if linked {
		logf("scanner: %s covers episode %s (%s) too", path, code, e.ID)
	}
}

// passOverDiscImage passes over the disc image at path: it is no title's
// file, so it makes no title and no asset, and the scan's report says so. A
// title whose file it is already (from before the scanner passed over disc
// images, or ingested) fails its steps that read it, for good
// (processing.FailDiscImage), and the report names it.
func (s *Scanner) passOverDiscImage(ctx context.Context, path string, res *scanResult) {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	n := model.ScanNote{Kind: model.ScanNoteUnsupported, Path: path, Reason: processing.DiscImageReason}
	var item string
	err := s.st.Pool().QueryRow(ctx, `SELECT item_id FROM com_nalet_katalog_playbackassets WHERE path = $1 AND isprimary = true
		ORDER BY item_id LIMIT 1`, path).Scan(&item)
	switch {
	case err == nil:
		n.ItemID = &item
		if err := s.steps.FailDiscImage(ctx, item); err != nil {
			logf("scanner: the steps of item %s, whose file %s is a disc image, could not be failed: %v", item, path, err)
		}
	case !errors.Is(err, pgx.ErrNoRows):
		logf("scanner: the title of %s could not be read: %v", path, err)
	}
	res.passes(ctx, path, model.ScanNoteUnsupported, n.ItemID)
	res.note(n)
}
