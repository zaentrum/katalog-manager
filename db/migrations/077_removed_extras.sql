-- 077_removed_extras.sql — the extras that left the catalog with their title (idempotent).
--
-- A title's extras are deleted with it, and the deletion log names items alone.
-- What the transcoder or the packager writes of an extra afterwards, under its
-- id, is told to be a leftover by this list (Query.leftovers), and only one
-- told so is ever removed. A row is written in the transaction that deletes the
-- extra's; an extra that left before this migration has none.
--   id         the extra's, the name its folders have
--   item_id    the title it was of, which the deletion log names
CREATE TABLE IF NOT EXISTS com_nalet_katalog_removedextras (
  id VARCHAR(36) PRIMARY KEY,
  item_id VARCHAR(36) NOT NULL,
  removedat TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- The titles and extras whose removal asked for their packages to go too. A
-- handoff written before the removal is a leftover to remove for one of these
-- alone: any other removal kept it, or what it was asked is not known. A row
-- is written, or an old one dropped, in the transaction of every delete.
--   id         the title's or the extra's
CREATE TABLE IF NOT EXISTS com_nalet_katalog_removedpackages (
  id VARCHAR(36) PRIMARY KEY
);
