-- 090_match_checks_rows.sql — the rows of com_nalet_katalog_matches for the
-- titles that have a tmdb id and none: those matched before the table, and any
-- whose id was written while the triggers did not run (change K.C48). One
-- statement, idempotent: the service runs it with the migration and again at
-- each start.
--
-- Such a title has revision 1, nobody and no time, no name, and the length and
-- the year of its row where they are its match's: the year by the rule that
-- tells a field's source (a locked title's counts as set by hand, 076), the
-- length of a movie that enrichment is through with and no lock keeps, and that
-- is whole minutes, as a match writes it (no file's probe writes a title's
-- row).
--
-- It waits for no title and no id: one a writer holds is left for the next
-- start. What it reads it holds against being removed or changed, so that no
-- row speaks of an id that is gone. What else it has to wait for, it waits for
-- less long than the database takes to look for a deadlock.
SET LOCAL lock_timeout = '400ms';
WITH missing AS MATERIALIZED (
  SELECT i.id FROM com_nalet_katalog_items i
  WHERE lower(btrim(i.type)) IN ('movie', 'series')
    AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_matches m WHERE m.item_id = i.id)
    AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids x WHERE x.item_id = i.id AND x.source = 'tmdb'))
INSERT INTO com_nalet_katalog_matches (item_id, tmdbid, revision, matchminutes, matchyear, searched)
SELECT i.id, e.id_of, 1,
  CASE WHEN lower(btrim(i.type)) = 'movie' AND NOT COALESCE(i.metadatalocked, false) AND i.durationms > 0
      AND i.durationms % 60000 = 0 AND done.ran
    THEN (i.durationms / 60000)::int END,
  CASE WHEN NOT EXISTS (SELECT 1 FROM com_nalet_katalog_handfields h WHERE h.item_id = i.id AND h.field = 'year')
      AND (i.fieldsources->>'year' = 'ENRICHMENT'
        OR i.fieldsources->>'year' IS NULL AND (done.ran OR EXISTS (
            SELECT 1 FROM com_nalet_katalog_itemexternalids x
            WHERE x.item_id = i.id AND x.source IN ('tmdb', 'tmdb-episode', 'imdb')
              AND COALESCE(x.setby, '') NOT IN ('handover', 'details', 'details-unknown')))
          AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_sidecarfiles f
            WHERE f.item_id = i.id AND f.role = 'details' AND f.gave->>'year' = i.year::text))
    THEN i.year END,
  true
FROM missing
JOIN com_nalet_katalog_items i ON i.id = missing.id
CROSS JOIN LATERAL (SELECT btrim(x.externalid) AS id_of FROM com_nalet_katalog_itemexternalids x
  WHERE x.item_id = i.id AND x.source = 'tmdb' ORDER BY x.id LIMIT 1 FOR SHARE SKIP LOCKED) e
CROSS JOIN LATERAL (SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p
  WHERE p.item_id = i.id AND p.step = 'tmdb' AND p.status = 'done') AS ran) done
WHERE e.id_of IS NOT NULL
FOR KEY SHARE OF i SKIP LOCKED
ON CONFLICT (item_id) DO NOTHING;
