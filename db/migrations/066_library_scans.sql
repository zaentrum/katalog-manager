-- 066_library_scans.sql — a scan of a library, and the files it lists (idempotent, after 061).
--
-- com_nalet_katalog_scanjobs
--   library_id   the library scanned; null for the scan that makes the first libraries, and for every scan
--                from before this migration
--   scope        full: the library's folders were walked; changes: the reported paths; null for a scan from
--                before this migration, or by a service from before it
--   trigger      admin, schedule, watch, nightly, service, startup or folder; startedby who or what that was
--   added, changed, gone, passedover   how many files, written while the scan runs
--   unlisted     how many of them com_nalet_katalog_scanfiles does not hold
-- One scan of a library runs at a time, whichever instance of the service runs it: idx_scanjobs_running lets
-- one row of a library say running. It leaves out the rows without a scope, so nothing that is there keeps
-- it from being built, and a service from before this migration beside this one is not held up.
--
-- com_nalet_katalog_scanfiles: a file a scan added, found changed, found gone or passed over, n its place in
-- the scan. path is the path inside the library's folder, folder that folder as the catalog writes it
-- (archive:/films), null for the default folder. outcome is added, changed, gone or passed; kind and reason
-- are the specification's. A reason that is the same for every file of its kind is not written: null, and the
-- service says it. There is no foreign key: a title that is deleted stays listed, and the service deletes a
-- scan's files, a few at a time, before the scan.
--
-- com_nalet_katalog_playbackassets
--   filemodifiedat   when the file was last modified as a scan read it; null before one did
--   missingsince     since when the title's file is gone; null while it is there
-- They are of the file at path: a row whose path is written loses both, also when it is the path it had, as its
-- writer gives it a file there (the trigger file_given), and one given another size loses filemodifiedat
-- (file_replaced), unless the writer sets them; a service from before this migration is served by it too.
-- idx_playbackassets_path finds a file by its path, which every scan does for every file it meets. It is a
-- hash index: a path may be longer than a B-tree's entry.
--
-- The columns may be null and have no default, so no row is written. What takes time is the index alone: the
-- assets are read once, with their readers and writers waiting: 0.2 seconds for the 200,000 of 100,000 titles
-- where it was measured, longer on a slow disk. A scan of 30,000 files that lists each takes 13 MB of
-- com_nalet_katalog_scanfiles, its index included; one that finds nothing new takes none. Set a
-- lock_timeout when applying it by hand (the service gives way after 3 seconds and tries again,
-- store.EnsureLibraryScans). Nothing of a title is marked changed.
-- Lowercase identifiers, like every com_nalet_katalog_* table.

ALTER TABLE com_nalet_katalog_scanjobs
  ADD COLUMN IF NOT EXISTS library_id VARCHAR(32),
  ADD COLUMN IF NOT EXISTS scope VARCHAR(10),
  ADD COLUMN IF NOT EXISTS trigger VARCHAR(10),
  ADD COLUMN IF NOT EXISTS startedby VARCHAR(255),
  ADD COLUMN IF NOT EXISTS added INTEGER,
  ADD COLUMN IF NOT EXISTS changed INTEGER,
  ADD COLUMN IF NOT EXISTS gone INTEGER,
  ADD COLUMN IF NOT EXISTS passedover INTEGER,
  ADD COLUMN IF NOT EXISTS unlisted INTEGER;
CREATE UNIQUE INDEX IF NOT EXISTS idx_scanjobs_running ON com_nalet_katalog_scanjobs ((COALESCE(library_id, '')))
  WHERE status = 'running' AND scope IS NOT NULL;

CREATE TABLE IF NOT EXISTS com_nalet_katalog_scanfiles (
  scanjob_id VARCHAR(36) NOT NULL,
  n INTEGER NOT NULL,
  folder TEXT,
  path TEXT NOT NULL,
  outcome VARCHAR(10) NOT NULL CONSTRAINT scanfiles_outcome CHECK (outcome IN ('added', 'changed', 'gone', 'passed')),
  kind VARCHAR(20) NOT NULL,
  reason TEXT,
  item_id VARCHAR(36));
-- By path, as a scan's files are read; a path longer than an index's entry is told by its beginning first.
CREATE UNIQUE INDEX IF NOT EXISTS idx_scanfiles_path
  ON com_nalet_katalog_scanfiles (scanjob_id, left(path, 500) COLLATE "C", n);

CREATE OR REPLACE FUNCTION com_nalet_katalog_file_replaced() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.filemodifiedat IS NOT DISTINCT FROM OLD.filemodifiedat THEN
    NEW.filemodifiedat := NULL;
  END IF;
  IF TG_NAME = 'file_given' AND NEW.missingsince IS NOT DISTINCT FROM OLD.missingsince THEN
    NEW.missingsince := NULL;
  END IF;
  RETURN NEW;
END $$;

LOCK TABLE com_nalet_katalog_playbackassets IN ACCESS EXCLUSIVE MODE;
ALTER TABLE com_nalet_katalog_playbackassets
  ADD COLUMN IF NOT EXISTS filemodifiedat TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS missingsince TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS idx_playbackassets_path ON com_nalet_katalog_playbackassets USING hash (path);
DROP TRIGGER IF EXISTS file_replaced ON com_nalet_katalog_playbackassets;
CREATE TRIGGER file_replaced BEFORE UPDATE OF sizebytes ON com_nalet_katalog_playbackassets
  FOR EACH ROW WHEN (OLD.sizebytes IS DISTINCT FROM NEW.sizebytes)
  EXECUTE FUNCTION com_nalet_katalog_file_replaced();
DROP TRIGGER IF EXISTS file_given ON com_nalet_katalog_playbackassets;
CREATE TRIGGER file_given BEFORE UPDATE OF path ON com_nalet_katalog_playbackassets
  FOR EACH ROW EXECUTE FUNCTION com_nalet_katalog_file_replaced();

-- Each role's rights on the items, on the scans' files too, as 061 gives them on the libraries.
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_scanfiles'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_scanfiles TO %s', r.may, r.who);
  END LOOP;
END $$;
