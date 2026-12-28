package storetest

import (
	"context"
	"testing"
	"time"

	"github.com/zaentrum/katalog-manager/internal/store"
)

// StatusView makes the view of a title's steps, as the platform's chart makes
// it (operator/platform/chart/files/sql/schema-extra.sql), and the name the
// service reads it by.
func StatusView(t testing.TB, st *store.Store) {
	t.Helper()
	Exec(t, st, `CREATE VIEW com_nalet_katalog_itemoverallstatus AS
SELECT
  i.id AS item_id,
  CASE
    WHEN COUNT(s.id) FILTER (WHERE s.status NOT IN ('skipped','not_applicable')) = 0
      THEN 'pending'
    WHEN COUNT(*) FILTER (WHERE s.status = 'failed') > 0
         AND COUNT(*) FILTER (WHERE s.status IN ('pending','in_progress')) = 0
         AND COUNT(*) FILTER (WHERE s.status = 'done') > 0
      THEN 'partial_failure'
    WHEN COUNT(*) FILTER (WHERE s.status = 'failed') > 0
         AND COUNT(*) FILTER (WHERE s.status IN ('pending','in_progress')) = 0
      THEN 'failed'
    WHEN COUNT(*) FILTER (WHERE s.status = 'in_progress') > 0
      THEN 'processing'
    WHEN COUNT(*) FILTER (WHERE s.status = 'pending') > 0
      THEN 'queued'
    WHEN COUNT(*) FILTER (WHERE s.status = 'done') > 0
      THEN 'complete'
    ELSE 'not_applicable'
  END AS overallstatus,
  COUNT(*) FILTER (WHERE s.status = 'done')           AS donecount,
  COUNT(*) FILTER (WHERE s.status = 'pending')        AS pendingcount,
  COUNT(*) FILTER (WHERE s.status = 'failed')         AS failedcount,
  COUNT(*) FILTER (WHERE s.status = 'in_progress')    AS inprogresscount,
  COUNT(*) FILTER (WHERE s.status = 'not_applicable') AS notapplicablecount,
  COUNT(s.id)                                         AS totalsteps,
  MAX(s.finishedat)                                   AS laststepfinishedat
FROM com_nalet_katalog_items i
LEFT JOIN com_nalet_katalog_itemprocessingsteps s ON s.item_id = i.id
GROUP BY i.id`)
	Exec(t, st, `CREATE VIEW katalogservice_itemoverallstatus AS
SELECT * FROM com_nalet_katalog_itemoverallstatus`)
}

// Shelf fills a catalog of Open with a little of everything the list of titles
// reads: movies, series with seasons, specials, an episode without a season
// and one another's file covers, a season and episodes of no series, an album
// and a track, with sizes, matches, files gone and steps in every state. It
// makes the status view (StatusView).
func Shelf(t testing.TB, st *store.Store) {
	t.Helper()
	StatusView(t, st)
	Exec(t, st, `INSERT INTO com_nalet_katalog_items (id, type, title, sorttitle, year, createdat, modifiedat,
		parent_id, seasonnumber, episodenumber) VALUES
		('m1', 'movie', 'The Harbour', 'Harbour, The', 1999, '2026-01-01', now(), NULL, NULL, NULL),
		('m2', 'movie', 'Kite', NULL, 2001, '2026-01-02', now(), NULL, NULL, NULL),
		('m3', 'movie', '=1+1', NULL, NULL, '2026-01-03', now(), NULL, NULL, NULL),
		('m4', 'movie', 'Über alles', NULL, 2001, '2026-01-03', now(), NULL, NULL, NULL),
		('s1', 'series', 'Lantern', NULL, 2010, '2026-01-04', now(), NULL, NULL, NULL),
		('sn1', 'season', 'Season 1', NULL, NULL, '2026-01-04', now(), 's1', 1, NULL),
		('e11', 'episode', 'First light', NULL, 2010, '2026-01-05', now(), 'sn1', 1, 1),
		('e12', 'episode', 'Second light', NULL, 2010, '2026-01-06', now(), 'sn1', 1, 2),
		('e13', 'episode', 'Winter', NULL, 2011, '2026-01-07', now(), 's1', 2, 1),
		('e14', 'episode', 'Loose end', NULL, NULL, '2026-01-08', now(), 's1', NULL, NULL),
		('s2', 'series', 'Meadow', NULL, 2015, '2026-01-09', now(), NULL, NULL, NULL),
		('s3', 'series', 'Orchard', NULL, 2010, '2026-01-10', now(), NULL, NULL, NULL),
		('o1', 'episode', 'The pruning', NULL, 2010, '2026-01-11', now(), 's3', 1, 1),
		('o0', 'episode', 'Behind the trees', NULL, 2010, '2026-01-12', now(), 's3', 0, 1),
		('sx', 'season', 'Lost season', NULL, NULL, '2026-01-13', now(), NULL, 1, NULL),
		('x1', 'episode', 'Lost episode', NULL, NULL, '2026-01-14', now(), 'sx', 1, 1),
		('x2', 'episode', 'Stray', NULL, 1988, '2026-01-15', now(), NULL, NULL, NULL),
		('al', 'album', 'Songs', NULL, 1990, '2026-01-16', now(), NULL, NULL, NULL),
		('tr', 'track', 'Song one', NULL, NULL, '2026-01-17', now(), 'al', NULL, NULL)`)
	Exec(t, st, `UPDATE com_nalet_katalog_items SET coveredby = 'e11' WHERE id = 'e12'`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_itemexternalids (id, item_id, source, externalid)
		VALUES ('mm1', 'm1', 'tmdb', '1'), ('ms1', 's1', 'tmdb', '2')`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_genres (id, name) VALUES ('g', 'Animation')`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_itemgenres (id, item_id, genre_id)
		VALUES ('g1', 'm1', 'g'), ('g2', 's1', 'g'), ('g3', 'x2', 'g')`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_itemsources (id, item_id, filename, sizebytes, state) VALUES
		('o-m1', 'm1', 'a.mkv', 5000000000, 'present'), ('o-e11', 'e11', 'b.mkv', 3000, 'present'),
		('o-o1', 'o1', 'c.mkv', 500, 'present'), ('o-x2', 'x2', 'd.mkv', 40, 'present')`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, codec, sizebytes, isprimary, kind) VALUES
		('p-m1', 'm1', '/p/m1', 'hvc1.2', 2000000000, false, 'packaged'),
		('p-e11', 'e11', '/p/e11', 'hvc1.2', 2000, false, 'packaged'),
		('a-m2', 'm2', '/o/m2', 'h264', 7, true, 'primary'),
		('a-tr', 'tr', '/o/tr', 'aac', 9, true, 'primary')`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_playbackassets (id, item_id, path, isprimary, missingsince) VALUES
		('a-m3', 'm3', '/o/m3', true, now()), ('a-e13', 'e13', '/o/e13', true, now())`)
	Exec(t, st, `INSERT INTO com_nalet_katalog_itemprocessingsteps (id, item_id, step, status) VALUES
		('m1p', 'm1', 'package', 'done'), ('m2p', 'm2', 'package', 'failed'), ('m3p', 'm3', 'package', 'pending'),
		('m4a', 'm4', 'analyze', 'done'), ('m4p', 'm4', 'package', 'failed'),
		('e11p', 'e11', 'package', 'done'), ('e12p', 'e12', 'enrich', 'done'), ('e13p', 'e13', 'package', 'in_progress'),
		('e14p', 'e14', 'package', 'not_applicable'), ('s2p', 's2', 'enrich', 'failed'),
		('o1p', 'o1', 'package', 'done'), ('o0p', 'o0', 'package', 'not_applicable')`)
}

// ShelfLists gives the shelf's matched series an episode list, with episodes
// the library lacks among them, one of a season it has nothing of and one to
// come. No match changes.
func ShelfLists(t testing.TB, st *store.Store) {
	t.Helper()
	if err := st.SaveEpisodeList(context.Background(), "s1", "2", false, []store.ListedEpisode{
		{Season: 1, Episode: 1, Title: "First light", AirDate: "2021-03-01"},
		{Season: 1, Episode: 2, Title: "Second light", AirDate: "2021-03-08"},
		{Season: 1, Episode: 3, Title: "A light unheld", AirDate: "2021-03-15"},
		{Season: 2, Episode: 1, Title: "Winter", AirDate: "2021-04-01"},
		{Season: 3, Episode: 1, Title: "Lantern to come", AirDate: "2200-01-01"}}, time.Now()); err != nil {
		t.Fatal(err)
	}
}
