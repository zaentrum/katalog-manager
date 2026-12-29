-- 085_storage_moves.sql — the titles that move to another storage (idempotent).
--
-- An admin has a title moved from the storage it is kept on to another one. A
-- row is a move, from its order until the folder it left is gone. A catalog with
-- one storage has none.
--   item_id     the title: a movie, a series (its own folder, without its
--               episodes) or an episode, of a file of several episodes the one
--               whose file it is. It outlives the title: a folder may still be
--               owed for one that was removed;
--   from, to    the ids of the two storages;
--   state       waiting, copying (its folder is copied, and each file read back),
--               checking (all of it is there, and what changed meanwhile is
--               looked at), moved (it lies on the new storage, and the old folder
--               is still there), stays, or over: it was ended before the title got
--               its new storage, and what its copy may have put there is still to
--               go. Nobody is shown one that is over;
--   reason      what a waiting one waits for: work, original, no-room,
--               storage-away, not-mounted, hours, turn or retry (it failed, and is
--               tried again); and why one stays: damaged, file-gone, not-a-file or
--               failed;
--   file        which file of it one stays for, by its path in the title's folder,
--               as versions/<id>/original.mkv; null where it is no single one;
--   askedby     who ordered it, null for one that began by itself;
--   bytes       what the title's folder holds;
--   copied, readback
--               how much of that is copied, and how much was read back;
--   since       since when the state, with its reason, is so;
--   switchedat  when the title got its new storage;
--   createdat   when it was ordered: the older one goes first;
--   folders     the title's folders below the top of either storage, as
--               movies/3f/<id>: with an episode's those of the episodes its file
--               covers. Kept, as a removed title can't be asked for them;
--   placed      its copy was whole and was to get the title's place on the new
--               storage: without a switch, something of it may lie there.
-- A title has one move that is not carried out yet at the most. One that still
-- owes an old folder, or is over, may stand beside it.
--
-- It rewrites no row and no path. A katalog-manager from before the migration
-- does not know the table and leaves it as it is.
--
-- What a role may do to the items it may do to this table, as in 070.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table. "from" and "to"
-- are words of SQL and are written in quotes.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_storagemoves (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  item_id VARCHAR(36) NOT NULL,
  "from" VARCHAR(36) NOT NULL,
  "to" VARCHAR(36) NOT NULL,
  state VARCHAR(10) NOT NULL DEFAULT 'waiting'
    CONSTRAINT ck_storagemoves_state CHECK (state IN ('waiting', 'copying', 'checking', 'moved', 'stays', 'over')),
  reason VARCHAR(20),
  file TEXT,
  askedby VARCHAR(255),
  bytes BIGINT NOT NULL DEFAULT 0,
  copied BIGINT NOT NULL DEFAULT 0,
  readback BIGINT NOT NULL DEFAULT 0,
  since TIMESTAMPTZ NOT NULL DEFAULT now(),
  switchedat TIMESTAMPTZ,
  createdat TIMESTAMPTZ NOT NULL DEFAULT now(),
  folders TEXT[] NOT NULL DEFAULT '{}',
  placed BOOLEAN NOT NULL DEFAULT false);

CREATE UNIQUE INDEX IF NOT EXISTS uq_storagemoves_open ON com_nalet_katalog_storagemoves (item_id) WHERE state NOT IN ('moved', 'over');
CREATE INDEX IF NOT EXISTS ix_storagemoves_item ON com_nalet_katalog_storagemoves (item_id);

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_storagemoves'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_storagemoves TO %s', r.may, r.who);
  END LOOP;
END $$;
