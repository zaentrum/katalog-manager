-- 090_match_checks_rows.sql — the rows of com_nalet_katalog_matches, which
-- 090_match_checks.sql made: what keeps them, and those of the titles matched
-- before (idempotent; change K.C48).
--
-- The revision and the id are kept right by a trigger on the titles' reference
-- ids, whoever writes them, also a server of an older release on this
-- database. It runs at the commit and sees the ids as the transaction leaves
-- them: an id taken away and written again by one transaction is no new match.
-- The match's row is the last lock a transaction takes.
--
-- A call that matches a title by hand says who calls in the setting
-- katalog.match_call, local to its transaction. While it is set, an id the
-- transaction takes away leaves the row as it stands, as the call is under way,
-- and an id an ADMIN writes is a new match also where it is the one the title
-- had.
--
-- A title matched before has revision 1, nobody and no time, no name, and the
-- length and the year of its row where they are its match's: the year by the
-- rule that tells a field's source (a locked title's counts as set by hand,
-- 076), the length of a movie that enrichment is through with and no lock
-- keeps, and that is whole minutes, as a match writes it (no file's probe
-- writes a title's row).

-- The ids' table alone is taken against writes, the titles' is only read: a
-- writer of both, in either order, waits for the one and no circle closes. It
-- is waited for less long than the database takes to look for a deadlock.
SET LOCAL lock_timeout = '400ms';
LOCK TABLE com_nalet_katalog_itemexternalids IN SHARE ROW EXCLUSIVE MODE;

-- The match of the titles whose tmdb id a transaction wrote, once it commits.
CREATE OR REPLACE FUNCTION katalog_match_id() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
  call TEXT := COALESCE(current_setting('katalog.match_call', true), '');
  ids TEXT[];
  tid TEXT;
  has TEXT;
  was com_nalet_katalog_matches%ROWTYPE;
BEGIN
  IF TG_OP = 'INSERT' THEN
    ids := ARRAY[NEW.item_id];
  ELSIF TG_OP = 'DELETE' THEN
    ids := ARRAY[OLD.item_id];
  ELSE
    ids := ARRAY(SELECT DISTINCT unnest(ARRAY[OLD.item_id, NEW.item_id]));
  END IF;
  FOREACH tid IN ARRAY ids LOOP
    -- A title that goes with its ids, and one that is no movie or series.
    IF NOT EXISTS (SELECT 1 FROM com_nalet_katalog_items i
        WHERE i.id = tid AND lower(btrim(i.type)) IN ('movie', 'series')) THEN
      CONTINUE;
    END IF;
    IF EXISTS (SELECT 1 FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = tid AND e.source = 'tmdb') THEN
      INSERT INTO com_nalet_katalog_matches (item_id) VALUES (tid) ON CONFLICT (item_id) DO NOTHING;
    END IF;
    SELECT * INTO was FROM com_nalet_katalog_matches WHERE item_id = tid FOR UPDATE;
    IF NOT FOUND THEN
      CONTINUE;
    END IF;
    -- Read once the row is held: what was committed meanwhile is seen.
    SELECT btrim(e.externalid) INTO has FROM com_nalet_katalog_itemexternalids e
      WHERE e.item_id = tid AND e.source = 'tmdb' ORDER BY e.id LIMIT 1;
    IF has IS NULL THEN
      IF call = '' THEN
        UPDATE com_nalet_katalog_matches SET tmdbid = NULL, matchminutes = NULL, matchyear = NULL, namediffers = false
          WHERE item_id = tid AND tmdbid IS NOT NULL;
      END IF;
    ELSIF was.tmdbid IS DISTINCT FROM has THEN
      UPDATE com_nalet_katalog_matches SET tmdbid = has, revision = revision + 1,
          matchedby = CASE WHEN call = '' THEN 'ENRICHMENT' ELSE call END, matchedat = statement_timestamp(),
          matchminutes = NULL, matchyear = NULL, namediffers = false, countedin = txid_current()
        WHERE item_id = tid;
    ELSIF call = 'ADMIN' AND TG_OP = 'INSERT' AND was.countedin IS DISTINCT FROM txid_current() THEN
      UPDATE com_nalet_katalog_matches SET revision = revision + 1, matchedby = call, matchedat = statement_timestamp(),
          countedin = txid_current()
        WHERE item_id = tid;
    END IF;
  END LOOP;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS katalog_match_added ON com_nalet_katalog_itemexternalids;
CREATE CONSTRAINT TRIGGER katalog_match_added
  AFTER INSERT ON com_nalet_katalog_itemexternalids
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (NEW.source = 'tmdb')
  EXECUTE FUNCTION katalog_match_id();
DROP TRIGGER IF EXISTS katalog_match_changed ON com_nalet_katalog_itemexternalids;
CREATE CONSTRAINT TRIGGER katalog_match_changed
  AFTER UPDATE OF source, externalid, item_id ON com_nalet_katalog_itemexternalids
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (NEW.source = 'tmdb' OR OLD.source = 'tmdb')
  EXECUTE FUNCTION katalog_match_id();
DROP TRIGGER IF EXISTS katalog_match_gone ON com_nalet_katalog_itemexternalids;
CREATE CONSTRAINT TRIGGER katalog_match_gone
  AFTER DELETE ON com_nalet_katalog_itemexternalids
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (OLD.source = 'tmdb')
  EXECUTE FUNCTION katalog_match_id();

-- The titles matched before.
INSERT INTO com_nalet_katalog_matches (item_id, tmdbid, revision, matchminutes, matchyear, searched)
SELECT i.id, e.id_of, 1,
  CASE WHEN lower(btrim(i.type)) = 'movie' AND NOT COALESCE(i.metadatalocked, false) AND i.durationms > 0
      AND i.durationms % 60000 = 0 AND done.ran
    THEN (i.durationms / 60000)::int END,
  CASE WHEN NOT EXISTS (SELECT 1 FROM com_nalet_katalog_handfields h WHERE h.item_id = i.id AND h.field = 'year')
      AND (i.fieldsources->>'year' = 'ENRICHMENT'
        OR i.fieldsources->>'year' IS NULL AND (done.ran OR e.matched) AND NOT EXISTS (
          SELECT 1 FROM com_nalet_katalog_sidecarfiles f
          WHERE f.item_id = i.id AND f.role = 'details' AND f.gave->>'year' = i.year::text))
    THEN i.year END,
  true
FROM com_nalet_katalog_items i
JOIN (SELECT x.item_id, (array_agg(btrim(x.externalid) ORDER BY x.id) FILTER (WHERE x.source = 'tmdb'))[1] AS id_of,
    bool_or(x.source IN ('tmdb', 'tmdb-episode', 'imdb')
      AND COALESCE(x.setby, '') NOT IN ('handover', 'details', 'details-unknown')) AS matched
  FROM com_nalet_katalog_itemexternalids x GROUP BY x.item_id) e ON e.item_id = i.id AND e.id_of IS NOT NULL
CROSS JOIN LATERAL (SELECT EXISTS (SELECT 1 FROM com_nalet_katalog_itemprocessingsteps p
  WHERE p.item_id = i.id AND p.step = 'tmdb' AND p.status = 'done') AS ran) done
WHERE lower(btrim(i.type)) IN ('movie', 'series')
ON CONFLICT (item_id) DO NOTHING;
