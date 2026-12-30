-- 089_other_facts.sql — what became of an original, of a version's check and
-- of a scan, as facts the service sends on the bus (idempotent). It needs 040,
-- 056 and 088, whose tables hold the facts until they are sent.
--
-- catalog.original.settled: an original was deleted (retired); an admin or an
-- automation holds one, or lets go of its hold (held, released); the deletion
-- gate keeps it (kept). catalog.version.verified: a full check of a version
-- found it whole, or broken. catalog.scan.finished: a scan ended, done or
-- failed.
--
-- A trigger writes each in the transaction of the statement that writes what
-- the fact says, whoever's statement it is, also a server's of an older
-- release on this database: rolled back, there is none. A hold and a broken
-- version are told by the statement itself (fact_write), as no column says
-- them. A title taken over into the library, or restored, tells nothing.
--
-- On an original (com_nalet_katalog_itemsources) and an extra
-- (com_nalet_katalog_itemextras):
--   keptfor      why the gate keeps it, as its codes in order: what was told
--                last. Emptied once the gate lets it go, and where it is
--                another file: the same reason after that is told again.
--
-- The names of the triggers begin with fact_, not with katalog_fact_: a server
-- of the release before this one counts those, and does not start where there
-- are more than its own.
ALTER TABLE com_nalet_katalog_itemsources ADD COLUMN IF NOT EXISTS keptfor TEXT[];
ALTER TABLE com_nalet_katalog_itemextras  ADD COLUMN IF NOT EXISTS keptfor TEXT[];

-- fact_write writes one fact of a title or an extra, with its type, or of none.
-- Without an event bus it writes nothing.
CREATE OR REPLACE FUNCTION fact_write(of_topic TEXT, of_title TEXT, of_extra TEXT, said JSONB) RETURNS void
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
  IF NOT EXISTS (SELECT 1 FROM com_nalet_katalog_factbus) THEN
    RETURN;
  END IF;
  INSERT INTO com_nalet_katalog_facts (topic, itemid, extraid, eventid, occurredat, data)
  VALUES (of_topic, of_title, of_extra, replace(gen_random_uuid()::text, '-', ''), statement_timestamp(),
    jsonb_strip_nulls(said || jsonb_build_object('type', CASE WHEN of_extra IS NOT NULL THEN 'extra'
      ELSE (SELECT i.type FROM com_nalet_katalog_items i WHERE i.id = of_title) END)));
END $$;

-- Three facts may be left out, and nothing waits long for them: the triggers
-- below that write them catch their own error, with a warning, which the
-- service logs too, and wait 2 seconds at most for a lock on the facts' table.

-- An original deleted. Its file has left its place by then, and is put back
-- where this transaction fails: so a fact that can't be written is no error of
-- it.
CREATE OR REPLACE FUNCTION fact_original_retired() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT SET lock_timeout = '2s' AS $$
BEGIN
  BEGIN
    IF TG_TABLE_NAME = 'com_nalet_katalog_itemextras' THEN
      PERFORM fact_write('catalog.original.settled', NULL, NEW.id,
        jsonb_build_object('outcome', 'retired', 'parentId', NEW.item_id, 'by', 'policy'));
    ELSE
      PERFORM fact_write('catalog.original.settled', NEW.item_id, NULL,
        jsonb_build_object('outcome', 'retired', 'sourceId', NEW.id,
          -- the version whose package stands for it, a superseded one's too
          'versionId', (SELECT v.id FROM com_nalet_katalog_itemversions v
            WHERE v.item_id = NEW.item_id AND v.state = 'complete' LIMIT 1),
          'by', CASE WHEN NEW.deletedby LIKE 'katalog-manager (retireOriginals, by %' THEN 'admin' ELSE 'policy' END));
    END IF;
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'catalog facts: that the original % was deleted could not be told: %', NEW.id, SQLERRM;
  END;
  RETURN NULL;
END $$;

-- The retire job deletes what it claimed, by the event it claimed it with.
DROP TRIGGER IF EXISTS fact_original_retired ON com_nalet_katalog_itemsources;
CREATE TRIGGER fact_original_retired
  AFTER UPDATE OF state ON com_nalet_katalog_itemsources
  FOR EACH ROW WHEN (NEW.state = 'deleted' AND OLD.state = 'retiring'
    AND NEW.retireeventid IS NOT NULL AND NEW.retireeventid IS NOT DISTINCT FROM OLD.retireeventid)
  EXECUTE FUNCTION fact_original_retired();
DROP TRIGGER IF EXISTS fact_original_retired ON com_nalet_katalog_itemextras;
CREATE TRIGGER fact_original_retired
  AFTER UPDATE OF sourcedeletedat ON com_nalet_katalog_itemextras
  FOR EACH ROW WHEN (NEW.sourcedeletedat IS NOT NULL AND NEW.sourcedeletedat IS DISTINCT FROM OLD.sourcedeletedat
    AND NEW.sourcepath IS NULL AND OLD.sourcepath IS NOT NULL)
  EXECUTE FUNCTION fact_original_retired();

-- An original the gate keeps, once for each change of why.
CREATE OR REPLACE FUNCTION fact_original_kept() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
  IF TG_TABLE_NAME = 'com_nalet_katalog_itemextras' THEN
    PERFORM fact_write('catalog.original.settled', NULL, NEW.id,
      jsonb_build_object('outcome', 'kept', 'parentId', NEW.item_id, 'reasons', to_jsonb(NEW.keptfor)));
  ELSE
    PERFORM fact_write('catalog.original.settled', NEW.item_id, NULL,
      jsonb_build_object('outcome', 'kept', 'sourceId', NEW.id, 'reasons', to_jsonb(NEW.keptfor)));
  END IF;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS fact_original_kept ON com_nalet_katalog_itemsources;
CREATE TRIGGER fact_original_kept
  AFTER UPDATE OF keptfor ON com_nalet_katalog_itemsources
  FOR EACH ROW WHEN (cardinality(NEW.keptfor) > 0 AND NEW.keptfor IS DISTINCT FROM OLD.keptfor)
  EXECUTE FUNCTION fact_original_kept();
DROP TRIGGER IF EXISTS fact_original_kept ON com_nalet_katalog_itemextras;
CREATE TRIGGER fact_original_kept
  AFTER UPDATE OF keptfor ON com_nalet_katalog_itemextras
  FOR EACH ROW WHEN (cardinality(NEW.keptfor) > 0 AND NEW.keptfor IS DISTINCT FROM OLD.keptfor)
  EXECUTE FUNCTION fact_original_kept();

-- Another file is another original: what was told of the one before says nothing
-- of it. Its hash tells, or its size where one of the two has no hash. The same
-- file in another place is the same. An extra whose record leaves the library,
-- as where a takeover is reverted, is left with nothing told of it either.
CREATE OR REPLACE FUNCTION fact_another_file() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.keptfor := NULL;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS fact_another_file ON com_nalet_katalog_itemsources;
CREATE TRIGGER fact_another_file
  BEFORE UPDATE OF qh1, sizebytes ON com_nalet_katalog_itemsources
  FOR EACH ROW WHEN (OLD.keptfor IS NOT NULL AND NEW.keptfor IS NOT DISTINCT FROM OLD.keptfor
    AND CASE WHEN NEW.qh1 IS NULL OR OLD.qh1 IS NULL THEN NEW.sizebytes IS DISTINCT FROM OLD.sizebytes
      ELSE NEW.qh1 <> OLD.qh1 END)
  EXECUTE FUNCTION fact_another_file();
DROP TRIGGER IF EXISTS fact_another_file ON com_nalet_katalog_itemextras;
CREATE TRIGGER fact_another_file
  BEFORE UPDATE OF sourceqh1, sourcesize, recordpath ON com_nalet_katalog_itemextras
  FOR EACH ROW WHEN (OLD.keptfor IS NOT NULL AND NEW.keptfor IS NOT DISTINCT FROM OLD.keptfor
    AND ((NEW.recordpath IS NULL AND OLD.recordpath IS NOT NULL)
      OR CASE WHEN NEW.sourceqh1 IS NULL OR OLD.sourceqh1 IS NULL THEN NEW.sourcesize IS DISTINCT FROM OLD.sourcesize
        ELSE NEW.sourceqh1 <> OLD.sourceqh1 END))
  EXECUTE FUNCTION fact_another_file();

-- An admin keeps a superseded original for good, which is a hold of it alone,
-- or accepts that one goes that was kept.
CREATE OR REPLACE FUNCTION fact_superseded_decided() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
BEGIN
  PERFORM fact_write('catalog.original.settled', NEW.item_id, NULL, jsonb_build_object(
    'outcome', CASE WHEN NEW.supersededdecision = 'keep' THEN 'held' ELSE 'released' END,
    'sourceId', NEW.id, 'by', 'admin'));
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS fact_superseded_decided ON com_nalet_katalog_itemsources;
CREATE TRIGGER fact_superseded_decided
  AFTER UPDATE OF supersededdecision ON com_nalet_katalog_itemsources
  FOR EACH ROW WHEN (NEW.supersededdecision IS DISTINCT FROM OLD.supersededdecision
    AND (NEW.supersededdecision = 'keep' OR (NEW.supersededdecision = 'accept' AND OLD.supersededdecision = 'keep')))
  EXECUTE FUNCTION fact_superseded_decided();

-- A version noted as checked in full. One noted by its chain alone was not.
-- A fact that can't be written is no error of the note: without it the check
-- would be lost, and with it an original that may go would stay.
CREATE OR REPLACE FUNCTION fact_version_whole() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT SET lock_timeout = '2s' AS $$
BEGIN
  BEGIN
    PERFORM fact_write('catalog.version.verified', NEW.item_id, NULL,
      jsonb_build_object('outcome', 'whole', 'versionId', NEW.id));
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'catalog facts: that the version % was found whole could not be told: %', NEW.id, SQLERRM;
  END;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS fact_version_whole ON com_nalet_katalog_itemversions;
CREATE TRIGGER fact_version_whole
  AFTER UPDATE OF verifiedat ON com_nalet_katalog_itemversions
  FOR EACH ROW WHEN (NEW.verifiedlevel = 'full' AND NEW.verifiedat IS NOT NULL
    AND NEW.verifiedat IS DISTINCT FROM OLD.verifiedat)
  EXECUTE FUNCTION fact_version_whole();

-- A scan that ran and ended, by its own word or by another's that took it for
-- lost: the first word counts. Its counts are what it had written by then: the
-- files it added (before migration 066 the titles), and those whose title the
-- catalog had, which a scan writes at its end alone. A fact that can't be
-- written is no error of the end: nobody ends a scan a second time.
CREATE OR REPLACE FUNCTION fact_scan_finished() RETURNS trigger
LANGUAGE plpgsql SET search_path FROM CURRENT SET lock_timeout = '2s' AS $$
BEGIN
  BEGIN
    PERFORM fact_write('catalog.scan.finished', NULL, NULL, jsonb_build_object(
      'scanId', NEW.id, 'outcome', NEW.status,
      'added', COALESCE((to_jsonb(NEW)->>'added')::int, NEW.itemsinserted, 0),
      'known', COALESCE(NEW.itemsupdated, 0)));
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'catalog facts: that the scan % ended could not be told: %', NEW.id, SQLERRM;
  END;
  RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS fact_scan_finished ON com_nalet_katalog_scanjobs;
CREATE TRIGGER fact_scan_finished
  AFTER UPDATE OF status ON com_nalet_katalog_scanjobs
  FOR EACH ROW WHEN (OLD.status = 'running' AND NEW.status IN ('done', 'failed'))
  EXECUTE FUNCTION fact_scan_finished();
