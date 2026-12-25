-- 078_held_packages.sql — the packages an original was held against (idempotent).
--
-- The retire job holds an original for what a package of its title lacks. It
-- asks again once the packages are not those it asked, as when numbers are
-- filled into a finished package:
--   holdpackages  the hash of the title's versions' .complete files as the
--                 original was held, null of a hold from before this migration,
--                 which is asked again once
-- The column may be null and has no default, so no row is written.
ALTER TABLE com_nalet_katalog_itemsources ADD COLUMN IF NOT EXISTS holdpackages VARCHAR(64);
