-- 091_failed_checks.sql — a check of a title's files that failed is kept
-- beside the version (idempotent). It needs 040 and 089, whose fact_write the
-- trigger below tells a broken version with.
--
-- On a version (com_nalet_katalog_itemversions):
--   failedat     when a check of its files that failed ended; NULL: the last
--                check did not fail
--   failure      what did not hold, the sentence the log has
--   failedfile   the file it names, under the version's folder
--   failedhow    'hash', 'missing', 'unlisted', 'unread'; '' for another reason
--   failedfact   whether the failure is one the fact catalog.version.verified
--                tells (outcome broken)
--   retryat      when the verifier reads it again at the earliest
--   checktries   the checks that failed or could not be noted, one after the
--                other: the wait doubles with each
--   wholeat      when it was last found whole by a check of every file
--
-- A version with a failure is not verified: the failing check empties
-- verifiedat and verifiedlevel. Only a check of every file that began after the
-- failing one ended verifies it again, whoever writes it (a server of an older
-- release too), and clears the failure.
--
-- The names of the triggers do not begin with fact_ or katalog_fact_: a server
-- of an earlier release counts those.
ALTER TABLE com_nalet_katalog_itemversions
  ADD COLUMN IF NOT EXISTS failedat   TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS failure    TEXT,
  ADD COLUMN IF NOT EXISTS failedfile TEXT,
  ADD COLUMN IF NOT EXISTS failedhow  VARCHAR(20),
  ADD COLUMN IF NOT EXISTS failedfact BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN IF NOT EXISTS retryat    TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS checktries INTEGER NOT NULL DEFAULT 0,
  ADD COLUMN IF NOT EXISTS wholeat    TIMESTAMPTZ;

-- What was verified in full before this migration was last found whole then.
-- It writes wholeat alone, which no fact is told of.
UPDATE com_nalet_katalog_itemversions SET wholeat = verifiedat
 WHERE verifiedlevel = 'full' AND verifiedat IS NOT NULL AND wholeat IS NULL;

CREATE OR REPLACE FUNCTION checked_version() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  noted BOOLEAN;
BEGIN
  -- a version that stands for no title any more keeps no failure, and one of
  -- another package none of the package before
  IF NEW.state IN ('superseded', 'removed')
     OR (TG_OP = 'UPDATE' AND NEW.packageid IS DISTINCT FROM OLD.packageid AND OLD.packageid IS NOT NULL) THEN
    NEW.failedat := NULL;
    NEW.failure := NULL;
    NEW.failedfile := NULL;
    NEW.failedhow := NULL;
    NEW.failedfact := false;
    NEW.retryat := NULL;
    NEW.checktries := 0;
  END IF;
  -- when it was found whole is noted of one that stands for no title too: a
  -- row written so was verified all the same
  IF NEW.verifiedat IS NULL THEN
    RETURN NEW;
  END IF;
  IF TG_OP = 'INSERT' THEN
    noted := true;
  ELSE
    noted := NEW.verifiedat IS DISTINCT FROM OLD.verifiedat OR NEW.verifiedlevel IS DISTINCT FROM OLD.verifiedlevel;
  END IF;
  IF NOT noted THEN
    RETURN NEW;
  END IF;
  IF NEW.failedat IS NOT NULL
     AND (NEW.verifiedlevel IS DISTINCT FROM 'full' OR NEW.verifiedat <= NEW.failedat) THEN
    -- the chain alone does not get round a failure, nor does a check that
    -- began before the failing one ended
    NEW.verifiedat := NULL;
    NEW.verifiedlevel := NULL;
  ELSIF NEW.verifiedlevel = 'full' THEN
    NEW.failedat := NULL;
    NEW.failure := NULL;
    NEW.failedfile := NULL;
    NEW.failedhow := NULL;
    NEW.failedfact := false;
    NEW.retryat := NULL;
    NEW.checktries := 0;
    NEW.wholeat := GREATEST(NEW.wholeat, NEW.verifiedat);
  END IF;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS checked_version ON com_nalet_katalog_itemversions;
CREATE TRIGGER checked_version
  BEFORE INSERT OR UPDATE ON com_nalet_katalog_itemversions
  FOR EACH ROW EXECUTE FUNCTION checked_version();

-- A version found broken is told once for each check that finds it. A fact
-- that can't be written is no error of the failure: without the failure the
-- version would count as whole.
CREATE OR REPLACE FUNCTION check_failed_told() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT SET lock_timeout = '2s' AS $$
BEGIN
  BEGIN
    PERFORM fact_write('catalog.version.verified', NEW.item_id, NULL,
      jsonb_build_object('outcome', 'broken', 'versionId', NEW.id));
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'catalog facts: that the version % was found broken could not be told: %', NEW.id, SQLERRM;
  END;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS check_failed_told ON com_nalet_katalog_itemversions;
CREATE TRIGGER check_failed_told
  AFTER UPDATE OF failedat ON com_nalet_katalog_itemversions
  FOR EACH ROW WHEN (NEW.failedfact AND NEW.failedat IS NOT NULL AND NEW.failedat IS DISTINCT FROM OLD.failedat)
  EXECUTE FUNCTION check_failed_told();

-- The files of the titles read again (change L.C33). On an original
-- (com_nalet_katalog_itemsources):
--   keptsha256  the hex hash the first check of it read, where its record has
--               none
--   wholeat     when a check of it that found it whole began
--   failedat, failure, failedhow, retryat, checktries  as on a version
ALTER TABLE com_nalet_katalog_itemsources
  ADD COLUMN IF NOT EXISTS keptsha256 VARCHAR(64),
  ADD COLUMN IF NOT EXISTS wholeat    TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS failedat   TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS failure    TEXT,
  ADD COLUMN IF NOT EXISTS failedhow  VARCHAR(20),
  ADD COLUMN IF NOT EXISTS retryat    TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS checktries INTEGER NOT NULL DEFAULT 0;

-- The next one to read is the first row of one of these.
CREATE INDEX IF NOT EXISTS ix_itemversions_new ON com_nalet_katalog_itemversions (completedat DESC NULLS LAST, id)
  WHERE state = 'complete' AND verifiedat IS NULL;
CREATE INDEX IF NOT EXISTS ix_itemversions_checked ON com_nalet_katalog_itemversions ((COALESCE(wholeat, completedat, createdat)), id)
  WHERE state = 'complete';
CREATE INDEX IF NOT EXISTS ix_itemversions_retry ON com_nalet_katalog_itemversions (retryat, id) WHERE failedat IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_itemversions_failed ON com_nalet_katalog_itemversions (item_id) WHERE failedat IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_itemsources_checked ON com_nalet_katalog_itemsources ((COALESCE(wholeat, recordedat, createdat)), id)
  WHERE state IN ('present', 'superseded');
CREATE INDEX IF NOT EXISTS ix_itemsources_retry ON com_nalet_katalog_itemsources (retryat, id) WHERE failedat IS NOT NULL;
CREATE INDEX IF NOT EXISTS ix_itemsources_failed ON com_nalet_katalog_itemsources (item_id) WHERE failedat IS NOT NULL;

-- What was found of an original says nothing of another file, and an original
-- that is no more keeps no failure.
CREATE OR REPLACE FUNCTION checked_original() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.sizebytes IS DISTINCT FROM OLD.sizebytes OR (OLD.qh1 IS NOT NULL AND NEW.qh1 IS DISTINCT FROM OLD.qh1) THEN
    NEW.keptsha256 := NULL;
    NEW.wholeat := NULL;
  ELSIF NEW.state NOT IN ('deleted', 'removed') THEN
    RETURN NEW;
  END IF;
  NEW.failedat := NULL;
  NEW.failure := NULL;
  NEW.failedhow := NULL;
  NEW.retryat := NULL;
  NEW.checktries := 0;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS checked_original ON com_nalet_katalog_itemsources;
CREATE TRIGGER checked_original
  BEFORE UPDATE ON com_nalet_katalog_itemsources
  FOR EACH ROW EXECUTE FUNCTION checked_original();

-- A title that stayed on its storage as damaged is tried again once a check
-- found it whole: the field's row of it goes. It is no error of the check.
CREATE OR REPLACE FUNCTION check_found_whole() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT SET lock_timeout = '2s' AS $$
BEGIN
  BEGIN
    IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass('com_nalet_katalog_storagemoves')
        AND attname = 'orderedby' AND NOT attisdropped) THEN
      DELETE FROM com_nalet_katalog_storagemoves
       WHERE item_id = NEW.item_id AND state = 'stays' AND reason = 'damaged' AND orderedby = 'field';
    END IF;
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'storage moves: that title % is whole again could not be told: %', NEW.item_id, SQLERRM;
  END;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS check_found_whole ON com_nalet_katalog_itemversions;
CREATE TRIGGER check_found_whole
  AFTER UPDATE ON com_nalet_katalog_itemversions
  FOR EACH ROW WHEN (OLD.failedat IS NOT NULL AND NEW.failedat IS NULL)
  EXECUTE FUNCTION check_found_whole();

DROP TRIGGER IF EXISTS check_found_whole ON com_nalet_katalog_itemsources;
CREATE TRIGGER check_found_whole
  AFTER UPDATE ON com_nalet_katalog_itemsources
  FOR EACH ROW WHEN (OLD.failedat IS NOT NULL AND NEW.failedat IS NULL)
  EXECUTE FUNCTION check_found_whole();
