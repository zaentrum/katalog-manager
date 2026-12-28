-- 083_volumes.sql — where katalog-manager has each volume mounted (idempotent).
--
-- The catalog keeps the full path of every file in katalog-manager's container.
-- A service that mounts nothing reads here which volume holds a path, and names
-- the file by its volume and the path on it:
--   name   the volume's: media, or one of MEDIA_VOLUMES or LIBRARY_VOLUMES
--   place  the folder it is mounted at in katalog-manager
--   since  since when it lies there
-- katalog-manager writes a line of each volume at its start. A volume that is
-- mounted no longer keeps its line, as titles may lie there. A line that names
-- another place than katalog-manager's own is put right where no path of the
-- records lies there; else katalog-manager does not start. No path of any other
-- table changes. A katalog-manager from before the migration does not know the
-- table and leaves it as it is.
--
-- Who may read the titles may read it.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table.
CREATE TABLE IF NOT EXISTS com_nalet_katalog_volumes (
  name  VARCHAR(30)   NOT NULL PRIMARY KEY,
  place VARCHAR(2048) NOT NULL CONSTRAINT uq_volumes_place UNIQUE,
  since TIMESTAMPTZ   NOT NULL DEFAULT now());

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_volumes'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_volumes TO %s', r.may, r.who);
  END LOOP;
END $$;
