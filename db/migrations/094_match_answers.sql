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

-- What a role may do to the items it may do to this table, as in 090.
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_matchanswers'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_matchanswers TO %s', r.may, r.who);
  END LOOP;
END $$;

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
-- written over, is another: in its place its size and its time tell, whatever its
-- quick hash says, which reads its two ends alone.
CREATE OR REPLACE FUNCTION katalog_same_files(was JSONB, now JSONB) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT jsonb_array_length(was) = jsonb_array_length(now) AND NOT EXISTS (
    SELECT 1 FROM jsonb_array_elements(was) w WHERE NOT EXISTS (
      SELECT 1 FROM jsonb_array_elements(now) n WHERE
        CASE WHEN w ? 'source' AND n ? 'source' THEN w->>'source' = n->>'source'
          WHEN n ? 'source' THEN w->>'asset' = n->>'asset' AND (n->>'first')::boolean
          ELSE w->>'asset' = n->>'asset' AND w->>'path' = n->>'path' END
        AND CASE WHEN w ? 'hash' AND n ? 'hash' THEN w->>'hash' = n->>'hash'
          ELSE COALESCE(w->>'size' = n->>'size', true) END
        AND (w->>'path' <> n->>'path' OR COALESCE(w->>'seen' = n->>'seen', true)
          AND COALESCE(w->>'modified' = n->>'modified', true))))
$$;

-- What an admin who looks at a title's match decides by, as one digest that says
-- nothing itself: whose match it is and which one, whether the title is described
-- by hand, the last answer and when it was given, an episode's numbers, and of
-- each file the title has now its row, its source, its size and its time; of one
-- without an original its package's. No path is in it: a file that moves is the
-- same.
CREATE OR REPLACE FUNCTION katalog_match_seen(tid TEXT) RETURNS TEXT
LANGUAGE sql STABLE SET search_path FROM CURRENT AS $$
  SELECT encode(sha256(convert_to(jsonb_build_array(i.id, m.item_id, COALESCE(m.revision, 0), m.tmdbid,
      extract(epoch FROM m.described)::text, i.seasonnumber, i.episodenumber,
      a.answer, extract(epoch FROM a.answeredat)::text,
      CASE WHEN f.now <> '[]' THEN (SELECT jsonb_agg(jsonb_build_array(e->'asset', e->'source', e->'size', e->'seen', e->'modified')
          ORDER BY e->>'asset') FROM jsonb_array_elements(f.now) e)
        ELSE (SELECT jsonb_agg(jsonb_build_array(p.id, p.sizebytes, to_jsonb(p)->>'filemodifiedat') ORDER BY p.id)
          FROM com_nalet_katalog_playbackassets p
          WHERE p.item_id = COALESCE(to_jsonb(i)->>'coveredby', i.id) AND p.kind = 'packaged') END)::text, 'UTF8')), 'hex')
  FROM com_nalet_katalog_items i
  LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
  LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
  LEFT JOIN com_nalet_katalog_matches m ON m.item_id = CASE WHEN lower(btrim(i.type)) NOT IN ('episode', 'season') THEN i.id
    WHEN lower(btrim(p.type)) = 'series' THEN p.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END
  LEFT JOIN com_nalet_katalog_matchanswers a ON a.item_id = i.id
  CROSS JOIN LATERAL (SELECT katalog_item_files(i.id) AS now) f
  WHERE i.id = tid
$$;
