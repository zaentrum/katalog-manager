-- 084_episode_lists.sql — the episodes each matched series has, as the
-- reference database lists them (K.C40, idempotent).
--
-- The catalog says of a matched series which of its episodes the library
-- lacks. It reads the list of them from the database the series is matched to
-- and compares it with the episodes it has. A listed episode is never an item:
-- nothing but these two tables holds one, so no view, count, collection or
-- export of the catalog shows what isn't there.
--   com_nalet_katalog_episodelists    a series' list: the match it was read of
--                                     (tmdbid), readat, when it was last read
--                                     whole, null while none of that match
--                                     was; triedat, when it was last asked
--                                     for; ended, whether the database has the
--                                     series as ended or cancelled, so that it
--                                     is read more seldom;
--   com_nalet_katalog_listedepisodes  the episodes of the list: season 1 or
--                                     more, number, title and the day it
--                                     aired or airs, either null where the
--                                     list names none.
-- What is missing is stored nowhere: it is worked out from the list and the
-- library as it is asked for. Both tables can be emptied, and are filled again
-- by asking. A series removed takes its list with it.
--
-- What a role may do to the items it may do to these tables, as in 070.
--
-- It makes two empty tables. The reference to the items keeps their writers
-- out, not their readers, for an instant; while another session holds the table
-- the service lets it wait 3 seconds, gives way and tries again
-- (store.EnsureEpisodeLists). Set a lock_timeout when applying it by hand, and
-- apply it as one transaction (psql --single-transaction).
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_episodelists (
  series_id VARCHAR(36) NOT NULL PRIMARY KEY
    CONSTRAINT fk_episodelists_series REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  tmdbid VARCHAR(120) NOT NULL,
  readat TIMESTAMPTZ,
  triedat TIMESTAMPTZ NOT NULL DEFAULT now(),
  ended BOOLEAN NOT NULL DEFAULT false);

CREATE TABLE IF NOT EXISTS com_nalet_katalog_listedepisodes (
  series_id VARCHAR(36) NOT NULL
    CONSTRAINT fk_listedepisodes_list REFERENCES com_nalet_katalog_episodelists (series_id) ON DELETE CASCADE,
  season INTEGER NOT NULL,
  episode INTEGER NOT NULL,
  title TEXT,
  airdate DATE,
  PRIMARY KEY (series_id, season, episode));

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_episodelists'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_episodelists, com_nalet_katalog_listedepisodes TO %s', r.may, r.who);
  END LOOP;
END $$;
