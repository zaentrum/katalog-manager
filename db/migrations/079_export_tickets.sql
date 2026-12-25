-- 079_export_tickets.sql — the tickets of exports (L.C17, idempotent).
--
-- An admin's client asks for an export's link (requestExport) and hands it to
-- the browser, which downloads the file without a bearer. The ticket in the
-- link starts one download, within 60 seconds. It is kept here, so that the
-- instance that answers the download need not be the one that made the link:
--   hash       the SHA-256 of the ticket, hex; the ticket itself is not kept
--   item_id    the title the link is of
--   source     package or original
--   actor      who asked for it, whom the export's log names
--   expiresat  until when it starts a download
-- A ticket goes with the download it starts, and a spent or expired one with
-- the next one asked for. Nobody but katalog-manager reads the table.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table.
CREATE TABLE IF NOT EXISTS com_nalet_katalog_exporttickets (
  hash      VARCHAR(64)  NOT NULL PRIMARY KEY,
  item_id   VARCHAR(36)  NOT NULL,
  source    VARCHAR(10)  NOT NULL,
  actor     VARCHAR(255) NOT NULL,
  expiresat TIMESTAMPTZ  NOT NULL
);
