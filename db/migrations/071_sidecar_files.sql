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
--   plaintext   it is plain text and no XML: listed once, not at every scan
--   gave        what it gave, the values that kept to their rules; of a file that
--               can no longer be read, what it gave before
--
-- com_nalet_katalog_handfields: a field of a title an admin set by hand, which
-- the title's own row does not say: title, sorttitle, year, description and
-- rating set with updateItem, genres with setItemGenres, neither of which locks
-- the title. Neither a file beside the title nor enrichment changes such a field.
--
-- com_nalet_katalog_beforefiles: what a title is called apart from the files
-- beside it: the name and year it had before a file first gave it one, of a
-- series the reference database's since its latest match; and beside them what
-- the file gave (filetitle, filesorttitle, fileyear). Enrichment searches by the
-- former while the title holds the file's, a show's folder finds a series by the
-- former, and the title has it again once no file gives another.
--
-- com_nalet_katalog_genresgone: a title whose genres were a file's that gives
-- them no more: its match's replace them at the next refresh that reaches the
-- reference database, also after a restart.
--
-- Where the catalog holds titles already, the setting scan.sidecars is made and
-- is off: an update changes no title until an admin switches the reading on. A
-- catalog without titles has no such setting, and the reading is on. That is
-- decided once, as the tables are made: a setting that is there stays.
--
-- It makes four empty tables and one index, on the genres' link table by title:
-- a scan reads and writes a title's genres as it reads its file, which without
-- the index reads the whole table each time. The index waits for the writes on
-- that table, and writes wait behind it; it is applied a few seconds at a time
-- (store.EnsureSidecarFiles). It changes no title and no column: a service from
-- before it runs on beside it. Lowercase identifiers, like every
-- com_nalet_katalog_* table.

DO $$
BEGIN
  IF to_regclass('com_nalet_katalog_sidecarfiles') IS NULL THEN
    INSERT INTO com_nalet_katalog_settings (id, createdat, modifiedat, key, valuetext, valuetype, description)
    SELECT gen_random_uuid()::varchar, now(), now(), 'scan.sidecars', 'off', 'string',
      'Whether a scan reads the details files beside titles: on or off.'
    WHERE EXISTS (SELECT 1 FROM com_nalet_katalog_items)
      AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_settings WHERE key = 'scan.sidecars');
  END IF;
END $$;

CREATE TABLE IF NOT EXISTS com_nalet_katalog_sidecarfiles (
  item_id VARCHAR(36) NOT NULL,
  role VARCHAR(10) NOT NULL CONSTRAINT sidecarfiles_role CHECK (role IN ('details', 'poster', 'backdrop', 'logo')),
  path TEXT NOT NULL,
  sizebytes BIGINT,
  modifiedat TIMESTAMPTZ,
  readat TIMESTAMPTZ NOT NULL,
  readable BOOLEAN NOT NULL,
  plaintext BOOLEAN NOT NULL DEFAULT false,
  gave JSONB NOT NULL DEFAULT '{}',
  PRIMARY KEY (item_id, role, path));

CREATE TABLE IF NOT EXISTS com_nalet_katalog_handfields (
  item_id VARCHAR(36) NOT NULL,
  field VARCHAR(30) NOT NULL,
  PRIMARY KEY (item_id, field));

CREATE TABLE IF NOT EXISTS com_nalet_katalog_beforefiles (
  item_id VARCHAR(36) NOT NULL PRIMARY KEY,
  title TEXT NOT NULL,
  sorttitle TEXT,
  year INTEGER,
  filetitle TEXT,
  filesorttitle TEXT,
  fileyear INTEGER);

CREATE TABLE IF NOT EXISTS com_nalet_katalog_genresgone (
  item_id VARCHAR(36) NOT NULL PRIMARY KEY);

CREATE INDEX IF NOT EXISTS idx_itemgenres_item ON com_nalet_katalog_itemgenres (item_id);

-- Each role's rights on the items, on these tables too, as 061 gives them on the
-- libraries.
DO $$
DECLARE r record; t text;
BEGIN
  FOREACH t IN ARRAY ARRAY['com_nalet_katalog_sidecarfiles', 'com_nalet_katalog_handfields',
      'com_nalet_katalog_beforefiles', 'com_nalet_katalog_genresgone'] LOOP
    FOR r IN SELECT DISTINCT a.privilege_type AS may,
        CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
      FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
      WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
        AND a.grantee <> (SELECT o.relowner FROM pg_class o WHERE o.oid = t::regclass) LOOP
      EXECUTE format('GRANT %s ON %I TO %s', r.may, t, r.who);
    END LOOP;
  END LOOP;
END $$;
