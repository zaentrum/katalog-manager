-- 095_wrong_counts.sql — how many people say that a title is another one than its
-- match (idempotent; change K.C52). It needs 090, 093 and 094.
--
-- com_nalet_katalog_wrongcounts, a row for each title of which a number was told,
-- gone with the title:
--   count       how many people say it. Who is not told, and so not kept
--   seq         the teller's own order: a lower one is an older number
--   owner, revision, answeredat
--               the match the number was told of (katalog_match_said)
--   toldat      when it was last told, the same one again included
--
-- A number says something only while the match and its last answer are the ones it
-- was told of. Nobody puts it to 0: an answer and a new match end it with their
-- own commit, those of a server of an older release too. And only for a day after
-- it was told: chino-api tells each once an hour, but for one it knows nothing of,
-- after its database or this one was put back to an earlier state. Whoever reads it
-- compares.
--
-- The new table refers to the titles', which is waited for less long than the
-- database takes to look for a deadlock.
SET LOCAL lock_timeout = '400ms';

CREATE TABLE IF NOT EXISTS com_nalet_katalog_wrongcounts (
  item_id    VARCHAR(36) NOT NULL PRIMARY KEY
    CONSTRAINT fk_wrongcounts_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  count      INTEGER NOT NULL,
  seq        BIGINT NOT NULL,
  owner      VARCHAR(36) NOT NULL,
  revision   INTEGER NOT NULL,
  answeredat TIMESTAMPTZ,
  toldat     TIMESTAMPTZ NOT NULL DEFAULT now());

-- What a role may do to the items it may do to this table, as in 090.
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_wrongcounts'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_wrongcounts TO %s', r.may, r.who);
  END LOOP;
END $$;

-- Which match a title has now and when an admin last said something of it: whose
-- match it is, the title's own id, an episode's series', '' for an episode of no
-- series; its revision, 0 for one that never had a match; and the later of the
-- title's last answer, whatever became of its file since, and of when it was
-- described by hand, an episode's series was. No row for no title. katalog-api
-- answers the same as a title's match.
CREATE OR REPLACE FUNCTION katalog_match_said(tid TEXT, OUT owner TEXT, OUT revision INTEGER, OUT at TIMESTAMPTZ) RETURNS SETOF record
LANGUAGE sql STABLE SET search_path FROM CURRENT AS $$
  SELECT COALESCE(o.id, ''), COALESCE(m.revision, 0), GREATEST(a.answeredat, m.described)
  FROM com_nalet_katalog_items i
  LEFT JOIN com_nalet_katalog_items p ON p.id = i.parent_id
  LEFT JOIN com_nalet_katalog_items g ON g.id = p.parent_id
  CROSS JOIN LATERAL (SELECT CASE WHEN lower(btrim(i.type)) NOT IN ('episode', 'season') THEN i.id
    WHEN lower(btrim(p.type)) = 'series' THEN p.id WHEN lower(btrim(g.type)) = 'series' THEN g.id END AS id) o
  LEFT JOIN com_nalet_katalog_matches m ON m.item_id = o.id
  LEFT JOIN com_nalet_katalog_matchanswers a ON a.item_id = i.id
  WHERE i.id = tid
$$;
