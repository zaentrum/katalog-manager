-- 090_match_checks.sql — what each match of a movie or a series was made by,
-- so that what speaks against it can be told (idempotent; change K.C48). It
-- needs 040, 071, 073 and 076, and 090_match_checks_count.sql and
-- 090_match_checks_rows.sql run after it, in a transaction of their own.
--
-- com_nalet_katalog_matches: a row for each title that has had a match, gone
-- with the title.
--   tmdbid        the id the row speaks of; NULL while the title has none
--   revision      rises by one with each new match, and never starts again
--   matchedby     ADMIN, AUTOMATION or ENRICHMENT, and matchedat when; NULL of
--                 a match from before the table
--   matchminutes  the match's own length, of a movie; NULL where the reference
--                 database names none, and until it is read
--   matchyear     the match's year
--   searchname    the name the title was searched by, cleaned; searchyear the
--                 year. It came from a file and leaves the database nowhere
--   searched      the two are settled: a later match keeps them
--   namediffers   the name is neither the match's title nor its original title
--   countedin     the transaction that raised the revision last
-- The table has no constraint beside its keys: the database writes a row that
-- breaks one into its log, the name with it.
--
-- What a role may do to the items it may do to this table, as in 070.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table.

-- The titles' table, which the key refers to, is waited for less long than the
-- database takes to look for a deadlock, and no other table is taken here:
-- whoever writes a title beside waits for this one alone.
SET LOCAL lock_timeout = '400ms';

CREATE TABLE IF NOT EXISTS com_nalet_katalog_matches (
  item_id VARCHAR(36) NOT NULL PRIMARY KEY
    CONSTRAINT fk_matches_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  tmdbid VARCHAR(120),
  revision INTEGER NOT NULL DEFAULT 0,
  matchedby VARCHAR(12),
  matchedat TIMESTAMPTZ,
  matchminutes INTEGER,
  matchyear INTEGER,
  searchname TEXT,
  searchyear INTEGER,
  searched BOOLEAN NOT NULL DEFAULT false,
  namediffers BOOLEAN NOT NULL DEFAULT false,
  countedin BIGINT);

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_matches'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_matches TO %s', r.may, r.who);
  END LOOP;
END $$;
