-- 080_storages.sql — the storages titles are kept on (idempotent).
--
-- A storage is a mounted volume that keeps titles. A catalog with one storage
-- has no row here, and no item names a storage: it behaves as before. The first
-- row is made together with the second, for the volume media.
--   com_nalet_katalog_storages       a storage: name, its volume's; newtitles,
--                                    whether new titles go to it, which exactly
--                                    one does; leavefree, how much of it stays
--                                    free, in per cent; whenfull, what new
--                                    titles do while it is full: wait, or the
--                                    name of the storage they go to; who made it
--                                    and when; and its last known state, since
--                                    when it is so, its size and free space;
--   com_nalet_katalog_items.storage_id
--                                    the storage a movie, a series or an episode
--                                    is kept on, NULL for the first one. A
--                                    storage an item names can't be deleted;
--   com_nalet_katalog_storageplaces  the room promised on a storage: item_id,
--                                    the title it is promised to, or while no
--                                    title has it askedfor, what was asked for;
--                                    bytes; askedby; renewedat, when it was last
--                                    asked for.
-- It rewrites no row and no path.
--
-- What a role may do to the items it may do to these tables, as in 070.
--
-- The new column keeps the readers and writers of the items out for an instant;
-- while another session holds the table the service lets it wait 3 seconds,
-- gives way and tries again (store.EnsureStorages). Set a lock_timeout when
-- applying it by hand, and apply it as one transaction (psql
-- --single-transaction).
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_storages (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  name VARCHAR(30) NOT NULL CONSTRAINT uq_storages_name UNIQUE,
  newtitles BOOLEAN NOT NULL DEFAULT false,
  leavefree INTEGER NOT NULL CONSTRAINT ck_storages_leavefree CHECK (leavefree BETWEEN 1 AND 50),
  whenfull VARCHAR(30) NOT NULL DEFAULT 'wait',
  createdby VARCHAR(255),
  createdat TIMESTAMPTZ NOT NULL DEFAULT now(),
  state VARCHAR(20),
  statesince TIMESTAMPTZ,
  sizebytes BIGINT,
  freebytes BIGINT);

CREATE UNIQUE INDEX IF NOT EXISTS uq_storages_newtitles ON com_nalet_katalog_storages (newtitles) WHERE newtitles;

ALTER TABLE com_nalet_katalog_items ADD COLUMN IF NOT EXISTS storage_id VARCHAR(36)
  CONSTRAINT fk_items_storage REFERENCES com_nalet_katalog_storages (id);

CREATE INDEX IF NOT EXISTS ix_items_storage ON com_nalet_katalog_items (storage_id) WHERE storage_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS com_nalet_katalog_storageplaces (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  storage_id VARCHAR(36) NOT NULL
    CONSTRAINT fk_storageplaces_storage REFERENCES com_nalet_katalog_storages (id) ON DELETE CASCADE,
  item_id VARCHAR(36)
    CONSTRAINT fk_storageplaces_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  askedfor VARCHAR(120),
  bytes BIGINT NOT NULL,
  askedby VARCHAR(255),
  renewedat TIMESTAMPTZ NOT NULL DEFAULT now());

CREATE INDEX IF NOT EXISTS ix_storageplaces_storage ON com_nalet_katalog_storageplaces (storage_id);
CREATE INDEX IF NOT EXISTS ix_storageplaces_item ON com_nalet_katalog_storageplaces (item_id) WHERE item_id IS NOT NULL;

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_storages'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_storages, com_nalet_katalog_storageplaces TO %s', r.may, r.who);
  END LOOP;
END $$;
