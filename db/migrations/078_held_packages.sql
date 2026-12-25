-- 078_held_packages.sql — the packages an original was held against (idempotent).
--
-- The retire job holds an original for what a package of its title lacks. Of
-- one held for numbers a package doesn't say, it asks again once the packages
-- are not those it asked, as when they are filled into a finished package:
--   holdpackages  the hash of the title's versions' .complete files as the
--                 original was held for them, '-' of a hold for anything else,
--                 null of a hold from before this migration
-- The column may be null and has no default, so no row is written.
ALTER TABLE com_nalet_katalog_itemsources ADD COLUMN IF NOT EXISTS holdpackages VARCHAR(64);
