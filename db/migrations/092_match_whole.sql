-- 092_match_whole.sql — what a match put right needs to leave nothing of the
-- match before it (idempotent; change K.C49). It needs 040 and 090.
--
-- On a title's match (com_nalet_katalog_matches):
--   ids        the match's reference ids, by their source: what the fact of the
--              next match says it was before. They stay when the title loses
--              its id. NULL of a match from before this
--   due        what is still to be fetched for the match: pictures, credits,
--              trailers, chapters. NULL once nothing is
--   duefor     the revision it is due for: of another it says nothing
--   duetries   how often it was tried and not all came
--   duenext    when it is tried next
--
-- On a chapter (com_nalet_katalog_itemchapters):
--   source     file (read from the title's own file) or lookup (found by its
--              match); NULL of one from before this, or of a server of an older
--              release
--
-- com_nalet_katalog_itemframes: the frame the analyzer took of a title's own
-- file, by the kind of picture it stands in for. A match's picture takes its
-- place among the title's pictures; it stands there again when that goes.
--
-- The function that counts the matches (090_match_checks_count.sql) also writes
-- the fact catalog.item.matched, in the transaction that makes the match,
-- whoever makes it, also a server of an older release on this database.
--
-- The titles' table is taken first, then the chapters', then the matches', in
-- the order of whoever writes them, and each is waited for less long than the
-- database takes to look for a deadlock.
SET LOCAL lock_timeout = '400ms';

CREATE TABLE IF NOT EXISTS com_nalet_katalog_itemframes (
  item_id     VARCHAR(36) NOT NULL
    CONSTRAINT fk_itemframes_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  kind        VARCHAR(20) NOT NULL,
  contenttype VARCHAR(80),
  bytes       BYTEA NOT NULL,
  takenat     TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (item_id, kind));

ALTER TABLE com_nalet_katalog_itemchapters ADD COLUMN IF NOT EXISTS source VARCHAR(12);

ALTER TABLE com_nalet_katalog_matches
  ADD COLUMN IF NOT EXISTS ids      JSONB,
  ADD COLUMN IF NOT EXISTS due      TEXT[],
  ADD COLUMN IF NOT EXISTS duefor   INTEGER,
  ADD COLUMN IF NOT EXISTS duetries INTEGER NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS duenext  TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_matches_due ON com_nalet_katalog_matches (duenext) WHERE due IS NOT NULL;

-- The reference ids of a title's match, by their source; NULL for none.
CREATE OR REPLACE FUNCTION katalog_match_ids(tid TEXT) RETURNS jsonb
LANGUAGE sql STABLE SET search_path FROM CURRENT AS $$
  SELECT jsonb_object_agg(x.source, x.id) FROM (
    SELECT DISTINCT ON (lower(btrim(e.source))) lower(btrim(e.source)) AS source, btrim(e.externalid) AS id
    FROM com_nalet_katalog_itemexternalids e
    WHERE e.item_id = tid AND lower(btrim(e.source)) IN ('tmdb', 'imdb', 'tvdb') AND btrim(e.externalid) <> ''
    ORDER BY lower(btrim(e.source)), e.id) x
$$;

-- The fact of a match: the first (had is NULL), or another one than had. It is
-- written while the match's row is held, and waits for nothing the sender
-- holds; for a change of the facts' tables it waits 2 seconds at most. A fact
-- that can't be written is no error of the match: a warning says so, which the
-- service logs.
CREATE OR REPLACE FUNCTION fact_item_matched(tid TEXT, had JSONB, call TEXT) RETURNS void
LANGUAGE plpgsql SET search_path FROM CURRENT SET lock_timeout = '2s' AS $$
DECLARE
  has JSONB := katalog_match_ids(tid);
BEGIN
  IF had->>'tmdb' = has->>'tmdb' THEN
    RETURN;
  END IF;
  PERFORM fact_write('catalog.item.matched', tid, NULL, jsonb_build_object(
    'outcome', CASE WHEN had IS NULL THEN 'matched' ELSE 'changed' END,
    'before', had, 'after', has,
    'by', CASE call WHEN 'ADMIN' THEN 'admin' WHEN 'AUTOMATION' THEN 'automation' ELSE 'enrichment' END));
EXCEPTION WHEN OTHERS THEN
  RAISE WARNING 'catalog facts: that the title % was matched could not be told: %', tid, SQLERRM;
END $$;

-- katalog_match_id is 090_match_checks_count.sql's, which says what it does;
-- new here are the ids it keeps and the fact.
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
          matchminutes = NULL, matchyear = NULL, namediffers = false, countedin = txid_current(),
          ids = katalog_match_ids(tid)
        WHERE item_id = tid;
      PERFORM fact_item_matched(tid,
        COALESCE(was.ids, CASE WHEN was.tmdbid IS NOT NULL THEN jsonb_build_object('tmdb', was.tmdbid) END), call);
    ELSIF call = 'ADMIN' AND TG_OP <> 'DELETE' AND was.countedin IS DISTINCT FROM txid_current() THEN
      UPDATE com_nalet_katalog_matches SET revision = revision + 1, matchedby = call, matchedat = statement_timestamp(),
          countedin = txid_current(), ids = katalog_match_ids(tid)
        WHERE item_id = tid;
    END IF;
  END LOOP;
  RETURN NULL;
END $$;
