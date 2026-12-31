-- 094_match_answers.sql — what an admin answered to a title's match
-- (idempotent; change K.C50). It needs 040 and 093.
--
-- com_nalet_katalog_matchanswers, one row of a title that was answered, its last
-- answer:
--   answer      RIGHT: the match is right; PART: the file is a part of it
--   answeredat  when. Who is not kept
--   owner       whose match it was: the title, or an episode's series
--   season, episode  which episode it was then; NULL of any other title
--   revision    which match of the owner's it was
--   files       the title's originals then (katalog_item_files)
--
-- An answer says something only while all of these are what they were. Nobody
-- takes one away where they are not: whoever reads it compares.
--
-- The new table refers to the titles', which is waited for less long than the
-- database takes to look for a deadlock.
SET LOCAL lock_timeout = '400ms';

CREATE TABLE IF NOT EXISTS com_nalet_katalog_matchanswers (
  item_id    VARCHAR(36) NOT NULL PRIMARY KEY
    CONSTRAINT fk_matchanswers_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  answer     VARCHAR(8) NOT NULL CHECK (answer IN ('RIGHT', 'PART')),
  answeredat TIMESTAMPTZ NOT NULL DEFAULT now(),
  owner      VARCHAR(36) NOT NULL,
  season     INTEGER,
  episode    INTEGER,
  revision   INTEGER NOT NULL,
  files      JSONB NOT NULL);

-- The originals a title has now, its own or, of an episode another one's file
-- covers, that one's: those that are there, else those its complete package was
-- made of. Of each what tells it from another: its row, a digest of its path,
-- its source, whether that is the first the title was given, its quick hash, its
-- size and when it was last modified, each where known.
CREATE OR REPLACE FUNCTION katalog_item_files(tid TEXT) RETURNS jsonb
LANGUAGE sql STABLE SET search_path FROM CURRENT AS $$
  WITH a AS (
    -- columns of 045 and 066 by their names: a catalog without them has none
    SELECT p.*, COALESCE(p.kind, 'primary') = 'primary' AS there, to_jsonb(p)->>'filemodifiedat' AS changed
    FROM com_nalet_katalog_items i
    JOIN com_nalet_katalog_playbackassets p ON p.item_id = COALESCE(to_jsonb(i)->>'coveredby', i.id)
    WHERE i.id = tid AND (p.isprimary AND COALESCE(p.kind, 'primary') = 'primary'
      OR p.kind = 'original' AND EXISTS (SELECT 1 FROM com_nalet_katalog_itemversions v
        WHERE v.item_id = p.item_id AND v.state = 'complete' AND p.sourceid = ANY (v.sourceids))))
  SELECT COALESCE(jsonb_agg(jsonb_strip_nulls(jsonb_build_object(
      'asset', a.id, 'path', md5(a.path), 'source', s.id, 'hash', s.qh1,
      'first', CASE WHEN s.id IS NOT NULL THEN NOT EXISTS (SELECT 1 FROM com_nalet_katalog_itemsources o
        WHERE o.item_id = s.item_id AND o.id <> s.id AND o.createdat <= s.createdat) END,
      'size', COALESCE(s.sizebytes, a.sizebytes), 'seen', a.sizebytes,
      'modified', extract(epoch FROM a.changed::timestamptz)::text)) ORDER BY a.id), '[]')
  FROM a LEFT JOIN com_nalet_katalog_itemsources s ON s.id = a.sourceid
  WHERE a.there OR NOT EXISTS (SELECT 1 FROM a t WHERE t.there)
$$;

-- Whether the originals were and are the same files. One that was moved, taken
-- into the library, packaged or deleted after its packaging is the same one: its
-- source tells, or its row where it had no source yet. One that was replaced, or
-- written over, is another.
CREATE OR REPLACE FUNCTION katalog_same_files(was JSONB, now JSONB) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT jsonb_array_length(was) = jsonb_array_length(now) AND NOT EXISTS (
    SELECT 1 FROM jsonb_array_elements(was) w WHERE NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(now) n WHERE
        CASE WHEN w ? 'source' AND n ? 'source' THEN w->>'source' = n->>'source'
          WHEN n ? 'source' THEN w->>'asset' = n->>'asset' AND (n->>'first')::boolean
          ELSE w->>'asset' = n->>'asset' AND w->>'path' = n->>'path' END
        AND CASE WHEN w ? 'hash' AND n ? 'hash' THEN w->>'hash' = n->>'hash'
          ELSE COALESCE(w->>'size' = n->>'size', true)
            AND (w->>'path' <> n->>'path' OR COALESCE(w->>'modified' = n->>'modified', true)) END
        AND (w->>'path' <> n->>'path' OR COALESCE(w->>'seen' = n->>'seen', true))))
$$;
