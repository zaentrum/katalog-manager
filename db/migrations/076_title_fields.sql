-- 076_title_fields.sql — a title's fields, a source each (idempotent; needs 071).
--
-- com_nalet_katalog_items.originaltitle: the title as the work was first
-- released, where that is not the title itself.
--
-- com_nalet_katalog_items.fieldsources: where the values of title, sorttitle,
-- originaltitle, year, tagline, description and genres come from: an object of
-- the field to FILES, ENRICHMENT or FILE_NAME. What an admin set is said by
-- com_nalet_katalog_handfields (071), which counts for more. A field that is
-- not named, as every one of a title from before this migration, is read by a
-- rule: FILES where a details file gives the value the title has, ENRICHMENT
-- where the title is matched, else FILE_NAME (store.FieldSourcesOf).
--
-- com_nalet_katalog_handfields: a locked title's title, sort title, year,
-- tagline and description are fields set by hand, a row each. A trigger writes
-- them whenever a title is locked, whoever locks it: a service from before this
-- migration, a hand-over, the console. Unlocking is the service's to write.
--
-- Once, as the columns are made: the titles locked today get those rows, and a
-- title that is not locked gets the original title its details file gave when it
-- was read. No other value of a title changes.
--
-- The columns may be null and have no default, so adding them rewrites no row,
-- and a service from before it runs on beside it. It locks the titles until it
-- is committed, and is applied a few seconds at a time
-- (store.EnsureTitleFields). Lowercase identifiers, like every
-- com_nalet_katalog_* table.

CREATE OR REPLACE FUNCTION com_nalet_katalog_items_kept_by_lock() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF to_regclass('com_nalet_katalog_handfields') IS NOT NULL THEN
    INSERT INTO com_nalet_katalog_handfields (item_id, field)
    SELECT NEW.id, f FROM unnest(ARRAY['title', 'sorttitle', 'year', 'tagline', 'description']) f
    ON CONFLICT DO NOTHING;
  END IF;
  RETURN NULL;
END $$;

DO $$
BEGIN
  IF to_regclass('com_nalet_katalog_handfields') IS NULL THEN
    RAISE EXCEPTION '076_title_fields.sql needs 071_sidecar_files.sql';
  END IF;
  IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = 'com_nalet_katalog_items'::regclass
      AND attname = 'fieldsources' AND NOT attisdropped) THEN
    RETURN;
  END IF;

  ALTER TABLE com_nalet_katalog_items
    ADD COLUMN IF NOT EXISTS originaltitle VARCHAR(255),
    ADD COLUMN fieldsources JSONB;

  DROP TRIGGER IF EXISTS kept_by_lock_made ON com_nalet_katalog_items;
  CREATE TRIGGER kept_by_lock_made AFTER INSERT ON com_nalet_katalog_items
    FOR EACH ROW WHEN (NEW.metadatalocked)
    EXECUTE FUNCTION com_nalet_katalog_items_kept_by_lock();
  DROP TRIGGER IF EXISTS kept_by_lock ON com_nalet_katalog_items;
  CREATE TRIGGER kept_by_lock AFTER UPDATE ON com_nalet_katalog_items
    FOR EACH ROW WHEN (NEW.metadatalocked AND NOT COALESCE(OLD.metadatalocked, false))
    EXECUTE FUNCTION com_nalet_katalog_items_kept_by_lock();

  INSERT INTO com_nalet_katalog_handfields (item_id, field)
  SELECT i.id, f FROM com_nalet_katalog_items i,
    unnest(ARRAY['title', 'sorttitle', 'year', 'tagline', 'description']) f
  WHERE i.metadatalocked
  ON CONFLICT DO NOTHING;

  UPDATE com_nalet_katalog_items i SET originaltitle = left(s.original, 255), modifiedat = now(),
    fieldsources = '{"originaltitle": "FILES"}'
  FROM (SELECT DISTINCT ON (item_id) item_id, gave->>'originalTitle' AS original
    FROM com_nalet_katalog_sidecarfiles
    WHERE role = 'details' AND COALESCE(gave->>'originalTitle', '') <> ''
    ORDER BY item_id, path COLLATE "C") s
  WHERE i.id = s.item_id AND NOT COALESCE(i.metadatalocked, false);
END $$;
