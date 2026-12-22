-- 068_library_watches.sql — whether the folders of a library are watched (idempotent, after 066).
--
-- com_nalet_katalog_librarywatches: a row for each library with the scan mode watch, written by the one
-- instance of the service that watches the folders, once it knows
--   library_id   the library; '' for the default folder while there is no library
--   state        on: every change in its folders is reported; unavailable: it is not, and the library is
--                scanned in full at intervals
--   note         why it is unavailable, a sentence of the specification
--   since        on: since when nothing went unreported, which a full scan that began after it covers;
--                unavailable: since when
-- The rows are of the instance that holds the lock of the scans the catalog starts by itself: with nobody
-- holding it they say nothing, and the next one empties the table first. A table of its own, as the library's
-- row may be locked by who changes it or moves its titles.
--
-- com_nalet_katalog_first_library(kind) (061) is the same but for the scan mode of the library it makes when
-- every library was deleted and each of them had the mode manual: that has it too, so that what nobody wanted
-- scanned is not scanned by itself after.
--
-- It makes one empty table and touches no other: a service from before it runs on beside it.
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_librarywatches (
  library_id VARCHAR(32) PRIMARY KEY,
  state VARCHAR(12) NOT NULL CONSTRAINT librarywatches_state CHECK (state IN ('on', 'unavailable')),
  note TEXT,
  since TIMESTAMPTZ NOT NULL);

-- The first library of the kind, made when there is none, as 061 has it (migration 068: the mode manual).
CREATE OR REPLACE FUNCTION com_nalet_katalog_first_library(wanted text) RETURNS varchar
LANGUAGE plpgsql AS $$
-- migration 068
DECLARE
  answer varchar;
  mode varchar;
  every integer;
  suffix integer := 1;
  newid varchar;
  newname varchar;
BEGIN
  IF wanted IS NULL OR wanted NOT IN ('movies', 'shows') THEN
    RAISE EXCEPTION 'no kind of library: %', wanted;
  END IF;
  FOR attempt IN 1..2 LOOP
    SELECT l.id INTO answer FROM com_nalet_katalog_libraries l
      JOIN com_nalet_katalog_libraryfolders f ON f.library_id = l.id AND f.isdefault
      WHERE l.kind = wanted AND l.deletedat IS NULL ORDER BY l.createdat, l.id LIMIT 1;
    IF answer IS NOT NULL THEN
      RETURN answer;
    END IF;
    IF attempt = 1 THEN
      PERFORM pg_advisory_xact_lock(hashtext('katalog-libraries/' || current_schema()));
    END IF;
  END LOOP;

  SELECT l.scanmode, l.scaninterval INTO mode, every FROM com_nalet_katalog_libraries l
    JOIN com_nalet_katalog_libraryfolders f ON f.library_id = l.id AND f.isdefault
    WHERE l.deletedat IS NULL ORDER BY l.createdat, l.id LIMIT 1;
  IF mode IS NULL THEN
    every := 60;
    mode := CASE WHEN EXISTS (SELECT 1 FROM com_nalet_katalog_items i
        WHERE i.library_id IS NULL AND com_nalet_katalog_library_kind(i.type) IS NOT NULL)
      OR (SELECT bool_and(l.scanmode = 'manual' AND l.deletedat IS NOT NULL) FROM com_nalet_katalog_libraries l)
      THEN 'manual' ELSE 'watch' END;
  END IF;

  LOOP
    newid := wanted || CASE WHEN suffix > 1 THEN '-' || suffix ELSE '' END;
    newname := initcap(wanted) || CASE WHEN suffix > 1 THEN ' ' || suffix ELSE '' END;
    EXIT WHEN NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries l
      WHERE l.id = newid OR (l.deletedat IS NULL AND lower(l.name) = lower(newname)));
    suffix := suffix + 1;
  END LOOP;
  INSERT INTO com_nalet_katalog_libraries (id, name, kind, scanmode, scaninterval, createdby, modifiedby)
    VALUES (newid, newname, wanted, mode, every, 'katalog-manager', 'katalog-manager');
  INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, isdefault, createdby)
    VALUES (gen_random_uuid()::varchar, newid, true, 'katalog-manager');
  RETURN newid;
END $$;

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
