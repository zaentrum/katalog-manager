-- 082_hold_owners.sql — a hold says who set it (idempotent).
--
--   com_nalet_katalog_items.retireholdby
--       who set the hold on the title's originals (retirehold): a person's
--       subject, or an automation's full name and its run;
--   com_nalet_katalog_items.retireholdautomation
--       the automation's full name where an automation set it, and null
--       otherwise. An automation releases only a hold that names it.
-- A hold from before has neither, and is no automation's.
--
-- A hold that is released names nobody, whoever releases it: the trigger sees
-- to that for a service from before this migration too, which clears
-- retirehold and nothing else, so that a later hold of its cannot be taken
-- for an automation's.
--
-- The new columns keep the readers and writers of the items out for an
-- instant; while another session holds the table the service lets it wait 3
-- seconds, gives way and tries again (store.EnsureHoldOwners). Applied after
-- 040, whose column retirehold it names.
ALTER TABLE com_nalet_katalog_items
  ADD COLUMN IF NOT EXISTS retireholdby VARCHAR(255),
  ADD COLUMN IF NOT EXISTS retireholdautomation VARCHAR(100);

CREATE OR REPLACE FUNCTION com_nalet_katalog_hold_released() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  NEW.retireholdby := NULL;
  NEW.retireholdautomation := NULL;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS hold_released ON com_nalet_katalog_items;
CREATE TRIGGER hold_released BEFORE UPDATE OF retirehold ON com_nalet_katalog_items
  FOR EACH ROW WHEN (NOT NEW.retirehold) EXECUTE FUNCTION com_nalet_katalog_hold_released();
