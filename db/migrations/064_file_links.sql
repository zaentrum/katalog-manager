-- 064_file_links.sql — which file a name is, of a file that has more than one (idempotent).
--
-- A file may have several names on disk (hard links): one file, which takes
-- its room once, however many titles name it. The catalog knows a title's
-- files by their paths, so a sum over them (GraphQL libraryStorage) would
-- count such a file once for each name. The scanner keeps here which file
-- each such name is:
--   path       the name, as the catalog records a file's path
--   file       the file, as its file system numbers it: "<device>:<inode>"
--   sizebytes  its size then. A row counts for a recorded file of that size
--              alone, so that a name given another file since is not taken
--              for the old one
--   seenat     when a scan last wrote it
-- A name gets a row once a scan meets it with more than one name, and keeps
-- it: a later scan that finds it another file or size writes that. Nothing but
-- the sum reads it, and without it every name counts as a file of its own.
-- Lowercase identifiers, like every com_nalet_katalog_* table.
CREATE TABLE IF NOT EXISTS com_nalet_katalog_filelinks (
  path VARCHAR(2048) NOT NULL PRIMARY KEY,
  file VARCHAR(48) NOT NULL,
  sizebytes BIGINT NOT NULL,
  seenat TIMESTAMPTZ NOT NULL DEFAULT now());
