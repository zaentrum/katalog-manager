-- 075_caption_scans.sql — the scans of every packet the captions backfill asks for (idempotent, after 058 and 060).
--
-- The deletion check takes "no closed captions" of an original only where the
-- windows of a read show none and a scan of every packet of its picture finds
-- none. The captions backfill asks for that scan where captions.scan is on.
-- What a scan found is part of its read's report (readreport, 060), as the
-- analyzer sent it; these columns say how the scan of each original stands.
--   claimscan        the claim (claimedat, claimtoken) asks for a scan
--   scanstate        none (complete, and it tells that there are no captions),
--                    captions (it found some), untold (complete, and it tells
--                    nothing: scanreason), failed (scanreason), form (of
--                    another form than the check reads), held (none is made:
--                    the check keeps the original whatever one finds); null:
--                    none was made
--   scanreason       why it failed, or tells nothing, or waits
--   scanfailures     scans of this file in a row that failed, or never
--                    reported
--   scanoverruns     scans of this file the end of the window cut
--   scanseconds      how long the longest of those ran
--   scancutat        when the last of them was cut
--   scannextat       when it may be handed out for a scan again
--   scansize, scanqh1, scanrecordedat
--                    the file, and its record, the above is of
--   scanform         the form of the scan kept
--   scanlogic        the record logic it was made by, as the analyzer says it
--   scanat           when its last report came
-- A hand-out for a scan is kept for a day (scan), for the scans' daily pace.
-- com_nalet_katalog_captionscanners keeps when a worker that can make a scan
-- last asked for work: whether anything would make one.
-- Lowercase identifiers, like every com_nalet_katalog_* table.
ALTER TABLE com_nalet_katalog_sourcecaptions
  ADD COLUMN IF NOT EXISTS claimscan BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS scanstate VARCHAR(8),
  ADD COLUMN IF NOT EXISTS scanreason VARCHAR(500),
  ADD COLUMN IF NOT EXISTS scanfailures INTEGER NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS scanoverruns INTEGER NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS scanseconds BIGINT,
  ADD COLUMN IF NOT EXISTS scancutat TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS scannextat TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS scansize BIGINT,
  ADD COLUMN IF NOT EXISTS scanqh1 VARCHAR(100),
  ADD COLUMN IF NOT EXISTS scanrecordedat TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS scanform INTEGER,
  ADD COLUMN IF NOT EXISTS scanlogic INTEGER,
  ADD COLUMN IF NOT EXISTS scanat TIMESTAMPTZ,
  DROP CONSTRAINT IF EXISTS sourcecaptions_scanstate;
ALTER TABLE com_nalet_katalog_sourcecaptions
  ADD CONSTRAINT sourcecaptions_scanstate CHECK (scanstate IS NULL
    OR scanstate IN ('none', 'captions', 'untold', 'failed', 'form', 'held'));
ALTER TABLE com_nalet_katalog_captionhandouts ADD COLUMN IF NOT EXISTS scan BOOLEAN NOT NULL DEFAULT false;
CREATE TABLE IF NOT EXISTS com_nalet_katalog_captionscanners (
  worker VARCHAR(255) PRIMARY KEY,
  seenat TIMESTAMPTZ NOT NULL);
CREATE INDEX IF NOT EXISTS idx_sourcecaptions_scanning ON com_nalet_katalog_sourcecaptions (source_id)
  WHERE claimscan AND claimedat IS NOT NULL;
