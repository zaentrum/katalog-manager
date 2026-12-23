-- 073_handed_over_identity.sql — where a title's identity comes from
-- (idempotent).
--
-- A scan can take a file before the addon that put it there hands it over
-- with its identity (POST /api/ingest). What the scan made by the file's name
-- gives way then, and what a person set does not, so the catalog keeps which
-- is which.
--
-- Per reference id (com_nalet_katalog_itemexternalids):
--   setby       'file': enrichment matched it by the file's name, or took it
--               from such a match; 'handover': it was handed over; 'person':
--               a match by hand; NULL: not known, as of every row from
--               before, which nothing replaces that did not before
-- Per title (com_nalet_katalog_items):
--   namedby     what its name, its series and its numbers come from: 'file',
--               'handover' or 'person' (someone changed the title since);
--               NULL: not known
--   handedover  it was handed over: the episodes its file covers are those the
--               hand-over says, and not those the file's name numbers
--   rematch     its texts and images are those of a match it has no more:
--               enrichment replaces them, and does not add to them
--
-- Lowercase identifiers, like every com_nalet_katalog_* table. Adding the
-- columns rewrites nothing: a default is a constant. The titles come before
-- their ids, as whoever writes both takes them.
ALTER TABLE com_nalet_katalog_items
  ADD COLUMN IF NOT EXISTS namedby VARCHAR(20),
  ADD COLUMN IF NOT EXISTS handedover BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS rematch BOOLEAN NOT NULL DEFAULT false;
ALTER TABLE com_nalet_katalog_itemexternalids
  ADD COLUMN IF NOT EXISTS setby VARCHAR(20);
