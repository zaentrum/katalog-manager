-- 071_sidecar_files.sql — the files beside a title that the catalog read (idempotent).
--
-- com_nalet_katalog_sidecarfiles: a file beside a title, one row each
--   item_id     the title
--   role        details (the .nfo file), poster, backdrop or logo
--   path        where it lies
--   sizebytes   its size as it was read
--   modifiedat  when it was last modified as it was read; NULL: it is read again
--   readat      when it was read
--   readable    whether it could be read
--   gave        what it gave, the values that kept to their rules; of a file that
--               can no longer be read, what it gave before
--
-- com_nalet_katalog_handfields: a field of a title an admin set by hand, which
-- the title's own row does not say: title, year, description and rating set
-- with updateItem, genres with setItemGenres, neither of which locks the title.
-- A file beside the title does not change such a field.
--
-- It makes two empty tables and one index, on the genres' link table by title:
-- a scan reads and writes a title's genres as it reads its file, which without
-- the index reads the whole table each time. It changes no row and no column:
-- a service from before it runs on beside it. Lowercase identifiers, like every
-- com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_sidecarfiles (
  item_id VARCHAR(36) NOT NULL,
  role VARCHAR(10) NOT NULL CONSTRAINT sidecarfiles_role CHECK (role IN ('details', 'poster', 'backdrop', 'logo')),
  path TEXT NOT NULL,
  sizebytes BIGINT,
  modifiedat TIMESTAMPTZ,
  readat TIMESTAMPTZ NOT NULL,
  readable BOOLEAN NOT NULL,
  gave JSONB NOT NULL DEFAULT '{}',
  PRIMARY KEY (item_id, role, path));

CREATE TABLE IF NOT EXISTS com_nalet_katalog_handfields (
  item_id VARCHAR(36) NOT NULL,
  field VARCHAR(30) NOT NULL,
  PRIMARY KEY (item_id, field));

CREATE INDEX IF NOT EXISTS idx_itemgenres_item ON com_nalet_katalog_itemgenres (item_id);

-- Each role's rights on the items, on these tables too, as 061 gives them on the
-- libraries.
DO $$
DECLARE r record; t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['com_nalet_katalog_sidecarfiles', 'com_nalet_katalog_handfields'] LOOP
    FOR r IN SELECT DISTINCT a.privilege_type AS may,
        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
      FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
      WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
        AND a.grantee <> (SELECT o.relowner FROM pg_class o WHERE o.oid = t::regclass) LOOP
      EXECUTE format('GRANT %s ON %I TO %s', r.may, t, r.who);
    END LOOP;
  END LOOP;
END $$;
