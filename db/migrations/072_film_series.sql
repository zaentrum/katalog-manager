-- 072_film_series.sql — which films were asked for their series of films (idempotent).
--
-- A film's series of films is one of its reference ids: a row of
-- com_nalet_katalog_itemexternalids with the source tmdb-collection. A film
-- without one either belongs to none or was never asked. These two tables say
-- which, and what is still to be read, so that a restart asks nothing twice:
--   com_nalet_katalog_filmseriesreads  a film that was asked: tmdbid, the id it
--                                      was asked by, so that a film matched
--                                      anew counts as not asked; readat, when
--                                      the reference database answered, none
--                                      while it has not; triedat, when it was
--                                      last asked; releasedate, the day of
--                                      release it gave, which orders the films
--                                      of one year in their collection;
--                                      otherfilm, that the film was matched to
--                                      another one while the reference database
--                                      did not answer, so that its series is
--                                      the one of the film it was;
--   com_nalet_katalog_filmseries       a series of films whose name, text and
--                                      pictures were asked for: readat, when
--                                      they were last read whole, triedat, when
--                                      they were last asked for.
-- No row says anything a person set: both tables can be emptied, and are filled
-- again by asking; a film noted as otherfilm then stays in its series until it
-- is matched again.
--
-- What a role may do to the items it may do to these tables, as in 070.
--
-- It makes two empty tables. The reference to the items keeps their writers
-- out, not their readers, for an instant; while another session holds the table
-- the service lets it wait 3 seconds, gives way and tries again
-- (store.EnsureFilmSeries). Set a lock_timeout when applying it by hand, and
-- apply it as one transaction (psql --single-transaction).
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_filmseriesreads (
  item_id VARCHAR(36) NOT NULL PRIMARY KEY
    CONSTRAINT fk_filmseriesreads_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  tmdbid VARCHAR(120) NOT NULL,
  readat TIMESTAMPTZ,
  triedat TIMESTAMPTZ NOT NULL DEFAULT now(),
  releasedate DATE,
  otherfilm BOOLEAN NOT NULL DEFAULT false);

CREATE TABLE IF NOT EXISTS com_nalet_katalog_filmseries (
  id VARCHAR(120) NOT NULL PRIMARY KEY,
  readat TIMESTAMPTZ,
  triedat TIMESTAMPTZ NOT NULL DEFAULT now());

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_filmseries'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_filmseriesreads, com_nalet_katalog_filmseries TO %s', r.may, r.who);
  END LOOP;
END $$;
