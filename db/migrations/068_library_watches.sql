-- 068_library_watches.sql — whether the folders of a library are watched (idempotent, after 066).
--
-- com_nalet_katalog_librarywatches: a row for each library with the scan mode watch, written by the one
-- instance of the service that watches the folders, once it knows
--   library_id   the library; '' for the default folder while there is no library
--   state        on: every change in its folders is reported; unavailable: it is not, and the library is
--                scanned in full every hour
--   note         why it is unavailable, a sentence of the specification
--   since        on: since when nothing went unreported, which a full scan that began after it covers;
--                unavailable: since when
-- The rows are of the instance that holds the lock of the scans the catalog starts by itself: with nobody
-- holding it they say nothing, and the next one empties the table first. A table of its own, as the library's
-- row may be locked by who changes it or moves its titles.
--
-- It makes one empty table and touches no other: a service from before it runs on beside it.
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_librarywatches (
  library_id VARCHAR(32) PRIMARY KEY,
  state VARCHAR(12) NOT NULL CONSTRAINT librarywatches_state CHECK (state IN ('on', 'unavailable')),
  note TEXT,
  since TIMESTAMPTZ NOT NULL);

-- Each role's rights on the items, on this table too, as 061 gives them on the libraries.
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_librarywatches'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_librarywatches TO %s', r.may, r.who);
  END LOOP;
END $$;
