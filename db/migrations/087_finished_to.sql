-- 087_finished_to.sql — where a storage's finished titles go (idempotent).
--
--   com_nalet_katalog_storages.finishedto
--               stay, or the name of the storage each title of this one moves to
--               by itself once it is finished. The name of a storage there is not
--               counts as stay;
--   com_nalet_katalog_storagemoves.orderedby
--               whose order a move is: an admin's, a flow's, or the field's above.
--               They go in this order. A title whose move of the field somebody
--               ended stays, for the reason ended.
--
-- It moves nothing: every storage has stay, and every move there is counts as an
-- admin's. A katalog-manager from before the migration doesn't know the two
-- columns: it orders no title by itself, and carries out the moves that were
-- ordered as it does an admin's.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table.

ALTER TABLE com_nalet_katalog_storages ADD COLUMN IF NOT EXISTS finishedto VARCHAR(30) NOT NULL DEFAULT 'stay';
ALTER TABLE com_nalet_katalog_storagemoves ADD COLUMN IF NOT EXISTS orderedby VARCHAR(10) NOT NULL DEFAULT 'admin'
  CONSTRAINT ck_storagemoves_orderedby CHECK (orderedby IN ('admin', 'flow', 'field'));
