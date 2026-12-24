-- 074_superseded_hold_check.sql — which deletion check held a superseded original (idempotent).
--
-- The retire job looks at a superseded original it holds (057) again once its
-- title has another master. It looks at it again too once the deletion check
-- has another number than the one that held it:
--   supersededholdcheck  the number of the check that held it, null of a hold
--                        from before this migration
-- The column may be null and has no default, so no row is written.
ALTER TABLE com_nalet_katalog_itemsources ADD COLUMN IF NOT EXISTS supersededholdcheck INTEGER;
