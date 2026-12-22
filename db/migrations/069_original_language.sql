-- 069_original_language.sql — a title's original language (idempotent).
--
-- The language a movie or a series was made in, as the reference database
-- (TMDB) says it, which the stream service marks a title's audio tracks in
-- that language by. Per title (com_nalet_katalog_items):
--   originallanguage  an ISO 639-2 code as a track's language is spelt
--                     ("eng", "deu", "yue"), zxx for a title without
--                     dialogue, und when TMDB was read and names none; NULL:
--                     never read
-- An episode carries none of its own: it was made in its series' language,
-- which a reader takes from the series. Enrichment writes it with the rest of
-- a title's details, and a backfill reads it once for the titles matched
-- before the column (internal/tmdb/originallanguage.go).
--
-- Lowercase identifiers, like every com_nalet_katalog_* table. Adding the
-- column rewrites nothing: it has no default.
ALTER TABLE com_nalet_katalog_items
  ADD COLUMN IF NOT EXISTS originallanguage VARCHAR(3);
