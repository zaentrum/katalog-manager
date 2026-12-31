-- 093_described_by_hand.sql — a movie or a series an admin describes by hand
-- (idempotent; change K.C8). It needs 090 and 092.
--
-- On a title's match (com_nalet_katalog_matches):
--   described  since when an admin describes the title by hand; NULL of any
--              other. Enrichment leaves such a title, and it has no match: one
--              made by hand, an admin's or an automation's, ends it
--
-- The matches' table alone is taken, and waited for less long than the database
-- takes to look for a deadlock.
SET LOCAL lock_timeout = '400ms';

ALTER TABLE com_nalet_katalog_matches ADD COLUMN IF NOT EXISTS described TIMESTAMPTZ;

-- katalog_match_id is 092_match_whole.sql's; new here is that a match by hand
-- ends that the title is described by hand. A server from before the setting
-- katalog.match_call says who matches with the id it writes (setby).
CREATE OR REPLACE FUNCTION katalog_match_id() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
  call TEXT := COALESCE(current_setting('katalog.match_call', true), '');
  ids TEXT[];
  tid TEXT;
  has TEXT;
  person BOOLEAN;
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
    has := NULL;
    person := NULL;
    SELECT btrim(e.externalid), COALESCE(to_jsonb(e)->>'setby', '') = 'person' INTO has, person
      FROM com_nalet_katalog_itemexternalids e WHERE e.item_id = tid AND e.source = 'tmdb' ORDER BY e.id LIMIT 1;
    IF has IS NULL THEN
      IF call = '' THEN
        UPDATE com_nalet_katalog_matches SET tmdbid = NULL, matchminutes = NULL, matchyear = NULL, namediffers = false
          WHERE item_id = tid AND tmdbid IS NOT NULL;
      END IF;
      CONTINUE;
    END IF;
    IF was.described IS NOT NULL AND (call <> '' OR person) THEN
      UPDATE com_nalet_katalog_matches SET described = NULL WHERE item_id = tid;
    END IF;
    IF was.tmdbid IS DISTINCT FROM has THEN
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
