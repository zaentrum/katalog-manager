-- 088_step_facts.sql — how each step of a title and of an extra ended, as facts
-- the service sends on the bus (idempotent). It needs 033, 039, 040 and 043.
--
-- A step ends when it turns done or skipped, or failed with no attempt left
-- (which may come later than the failure, when the retry it had is taken
-- away). A transcode that copied the video says so as not_applicable, and ends
-- too. The fact is written by a trigger, in the transaction that ends the
-- step, whoever's statement it is: the report of a worker, the reaper, the
-- retire job, or a server of an older release on this database. An end that
-- is rolled back leaves no fact. The trigger runs at the commit, and sees the
-- step as the ending statement left it.
--
-- What looks like an end and is none says so itself: the statement sets
-- factquiet to statement_timestamp(), and no fact is written of that write. A
-- later statement's time is another, so the mark says nothing of its writes.
--
-- com_nalet_katalog_facts: the facts that wait to be sent, in the order they
-- were written. The service's sender removes a fact once the bus has it, and
-- drops one that has waited 7 days.
--   topic        the topic's name without the tenant's prefix
--   itemid       the title; extraid instead for an extra
--   eventid      names the message, the same each time it is sent
--   occurredat   when the step ended
--   data         what the message is made of: the step, its status, its error
--                and details as the catalog keeps them (read for the reason,
--                never sent), its worker's reason code, its runs, the run of
--                the automation that asked, the title's type, the version a
--                package made
--
-- com_nalet_katalog_factbus: a row means the service has an event bus. With
-- none there, no fact is written. The service sets it at each start.
--
-- On a step (com_nalet_katalog_itemprocessingsteps):
--   reasoncode, reasoncodeat   its worker's word for how the run ended, and
--                              when: it counts for the report that carried it
--   runid, runsetat            the run of the automation that set the step
--                              back, and the statement that wrote it; gone
--                              once anybody else sets it back
--   factversion, factversionat the version completed last while the step was
--                              the title's package step, and when
--   factquiet                  the statement whose write is no end
-- On an extra: reasoncode, reasoncodeat, the same, and failedstep, the step
-- of its last failed run. On a queued re-encode: runid.
CREATE TABLE IF NOT EXISTS com_nalet_katalog_facts (
  id BIGSERIAL PRIMARY KEY,
  topic TEXT, itemid TEXT, extraid TEXT, eventid TEXT, occurredat TIMESTAMPTZ, data JSONB);
CREATE INDEX IF NOT EXISTS idx_facts_topic ON com_nalet_katalog_facts (topic, id);
CREATE TABLE IF NOT EXISTS com_nalet_katalog_factbus (present BOOLEAN PRIMARY KEY DEFAULT true CHECK (present));

ALTER TABLE com_nalet_katalog_itemprocessingsteps
  ADD COLUMN IF NOT EXISTS reasoncode    TEXT,
  ADD COLUMN IF NOT EXISTS reasoncodeat  TIMESTAMP,
  ADD COLUMN IF NOT EXISTS runid         TEXT,
  ADD COLUMN IF NOT EXISTS runsetat      TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS factversion   TEXT,
  ADD COLUMN IF NOT EXISTS factversionat TIMESTAMP,
  ADD COLUMN IF NOT EXISTS factquiet     TIMESTAMPTZ;
ALTER TABLE com_nalet_katalog_itemextras
  ADD COLUMN IF NOT EXISTS reasoncode   TEXT,
  ADD COLUMN IF NOT EXISTS reasoncodeat TIMESTAMPTZ,
  ADD COLUMN IF NOT EXISTS failedstep   TEXT;
ALTER TABLE com_nalet_katalog_reencodequeue
  ADD COLUMN IF NOT EXISTS runid TEXT;

-- The fact of a step's end.
CREATE OR REPLACE FUNCTION katalog_fact_step_ended() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
  since TIMESTAMP;
  version TEXT;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM com_nalet_katalog_factbus) THEN
    RETURN NULL;
  END IF;
  -- The version this run of the package made: one completed since the run
  -- began, and since the step last ended. It is read now, at the commit, as
  -- the transaction may complete it after the step's write.
  IF NEW.step = 'package' AND NEW.status = 'done' THEN
    since := NEW.startedat;
    IF TG_OP = 'UPDATE' THEN
      since := GREATEST(NEW.startedat, OLD.finishedat);
    END IF;
    SELECT s.factversion INTO version FROM com_nalet_katalog_itemprocessingsteps s
      WHERE s.id = NEW.id AND (since IS NULL OR s.factversionat >= since);
  END IF;
  INSERT INTO com_nalet_katalog_facts (topic, itemid, eventid, occurredat, data)
  VALUES ('catalog.step.ended', NEW.item_id, replace(gen_random_uuid()::text, '-', ''), statement_timestamp(),
    jsonb_build_object(
      'step', NEW.step,
      'status', NEW.status,
      'error', left(NEW.error, 600),
      'details', left(NEW.details, 200),
      'code', CASE WHEN NEW.reasoncodeat IS NOT DISTINCT FROM NEW.modifiedat THEN NEW.reasoncode END,
      'attempt', NEW.attempts,
      'runId', NEW.runid,
      'type', (SELECT i.type FROM com_nalet_katalog_items i WHERE i.id = NEW.item_id),
      'versionId', version));
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS katalog_fact_step_added ON com_nalet_katalog_itemprocessingsteps;
CREATE CONSTRAINT TRIGGER katalog_fact_step_added
  AFTER INSERT ON com_nalet_katalog_itemprocessingsteps
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (NEW.factquiet IS DISTINCT FROM statement_timestamp()
    AND (NEW.status IN ('done', 'skipped')
      OR (NEW.status = 'failed' AND NEW.nextretryat IS NULL)
      OR (NEW.status = 'not_applicable' AND NEW.step = 'transcode')))
  EXECUTE FUNCTION katalog_fact_step_ended();

-- An update ends a step when it turns it, or takes the retry away of a step
-- that is failed already. A report that says again what the step says is none.
DROP TRIGGER IF EXISTS katalog_fact_step_ended ON com_nalet_katalog_itemprocessingsteps;
CREATE CONSTRAINT TRIGGER katalog_fact_step_ended
  AFTER UPDATE OF status, nextretryat ON com_nalet_katalog_itemprocessingsteps
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN (NEW.factquiet IS DISTINCT FROM statement_timestamp()
    AND ((NEW.status IS DISTINCT FROM OLD.status
        AND (NEW.status IN ('done', 'skipped')
          OR (NEW.status = 'failed' AND NEW.nextretryat IS NULL)
          OR (NEW.status = 'not_applicable' AND NEW.step = 'transcode')))
      OR (NEW.status = 'failed' AND OLD.status = 'failed'
        AND OLD.nextretryat IS NOT NULL AND NEW.nextretryat IS NULL)))
  EXECUTE FUNCTION katalog_fact_step_ended();

-- A step that had ended and is set back is no longer the run's of the
-- automation that set it back before, unless this statement says whose it is.
-- A statement that sets back steps that may wait or run says so itself.
CREATE OR REPLACE FUNCTION katalog_fact_set_back() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.runid := NULL;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS katalog_fact_set_back ON com_nalet_katalog_itemprocessingsteps;
CREATE TRIGGER katalog_fact_set_back
  BEFORE UPDATE OF status ON com_nalet_katalog_itemprocessingsteps
  FOR EACH ROW
  WHEN (OLD.runid IS NOT NULL AND NEW.status = 'pending' AND OLD.status NOT IN ('pending', 'in_progress')
    AND NEW.runsetat IS DISTINCT FROM statement_timestamp())
  EXECUTE FUNCTION katalog_fact_set_back();

-- The version a package makes is noted on the title's package step, for the
-- fact of its end. Nothing else of the step changes: the reaper reads its
-- modifiedat.
CREATE OR REPLACE FUNCTION katalog_fact_version_complete() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
  UPDATE com_nalet_katalog_itemprocessingsteps SET factversion = NEW.id, factversionat = LOCALTIMESTAMP
    WHERE item_id = NEW.item_id AND step = 'package';
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS katalog_fact_version_added ON com_nalet_katalog_itemversions;
CREATE TRIGGER katalog_fact_version_added
  AFTER INSERT ON com_nalet_katalog_itemversions
  FOR EACH ROW WHEN (NEW.state = 'complete')
  EXECUTE FUNCTION katalog_fact_version_complete();
DROP TRIGGER IF EXISTS katalog_fact_version_completed ON com_nalet_katalog_itemversions;
CREATE TRIGGER katalog_fact_version_completed
  AFTER UPDATE OF state ON com_nalet_katalog_itemversions
  FOR EACH ROW WHEN (NEW.state = 'complete' AND OLD.state IS DISTINCT FROM 'complete')
  EXECUTE FUNCTION katalog_fact_version_complete();

-- The fact of an extra's end. An extra has no step rows: its state says where
-- it stands. Its transcode ends when it is transcoded, its package when it is
-- ready (or is recorded while its file is missing), either when it is failed;
-- and one marked missing while a retry was due ends failed, file-missing.
CREATE OR REPLACE FUNCTION katalog_fact_extra_ended() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
  ended TEXT;
  status TEXT := 'done';
  code TEXT;
BEGIN
  IF NOT EXISTS (SELECT 1 FROM com_nalet_katalog_factbus) THEN
    RETURN NULL;
  END IF;
  IF NEW.reasoncodeat IS NOT DISTINCT FROM NEW.modifiedat THEN
    code := NEW.reasoncode;
  END IF;
  CASE NEW.state
    WHEN 'transcoded' THEN ended := 'transcode';
    WHEN 'ready' THEN ended := 'package';
    WHEN 'failed' THEN
      status := 'failed';
      ended := CASE WHEN OLD.state IN ('transcoded', 'packaging') THEN 'package' ELSE 'transcode' END;
    ELSE
      IF OLD.state = 'missing' THEN
        ended := 'package';
      ELSE
        status := 'failed';
        code := 'file-missing';
        ended := COALESCE(NEW.failedstep, 'transcode');
      END IF;
  END CASE;
  INSERT INTO com_nalet_katalog_facts (topic, extraid, eventid, occurredat, data)
  VALUES ('catalog.step.ended', NEW.id, replace(gen_random_uuid()::text, '-', ''), statement_timestamp(),
    jsonb_build_object(
      'step', ended,
      'status', status,
      'error', CASE WHEN status = 'failed' THEN left(NEW.error, 600) END,
      'code', code,
      'attempt', NEW.attempts,
      'type', 'extra',
      'parentId', NEW.item_id));
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS katalog_fact_extra_ended ON com_nalet_katalog_itemextras;
CREATE CONSTRAINT TRIGGER katalog_fact_extra_ended
  AFTER UPDATE OF state ON com_nalet_katalog_itemextras
  DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
  WHEN ((NEW.state = 'transcoded' AND OLD.state NOT IN ('transcoded', 'packaging', 'ready', 'missing'))
    OR (NEW.state = 'ready' AND OLD.state NOT IN ('ready', 'missing'))
    OR (NEW.state = 'failed' AND OLD.state <> 'failed')
    OR (NEW.state = 'missing' AND OLD.state = 'missing' AND NEW.packagedat IS DISTINCT FROM OLD.packagedat
      AND OLD.packagedat IS DISTINCT FROM OLD.modifiedat)
    OR (NEW.state = 'missing' AND OLD.state NOT IN ('missing', 'ready', 'failed') AND OLD.failures > 0))
  EXECUTE FUNCTION katalog_fact_extra_ended();
