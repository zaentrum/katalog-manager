-- 062_first_libraries.sql — the first libraries of a catalog that holds titles, and every title in the one of its kind (idempotent, after 061).
--
-- A catalog from before 061 holds titles that have no library. In one
-- transaction: when it holds a movie, "Movies" is made and every movie put
-- into it; when it holds a series, a season or an episode, "Shows" is made
-- and every one of them put into it; both on the default folder, with the
-- scan mode manual (com_nalet_katalog_first_library). A catalog that holds no
-- title gets no library here. Nothing else of a title changes, modifiedat
-- neither.
--
-- It puts a title into a library only when it has none, so applied again it
-- changes nothing. The items' writers, one that only locks a row (SELECT ...
-- FOR UPDATE or FOR SHARE) too, wait until it commits, and it waits for those
-- under way before it holds anything: so none that has locked or changed a row
-- waits for it while it waits for that row. The items' readers do not wait.
DO $$
DECLARE
  wanted text;
  place varchar;
BEGIN
  LOCK TABLE com_nalet_katalog_items IN EXCLUSIVE MODE;
  FOREACH wanted IN ARRAY ARRAY['movies', 'shows'] LOOP
    IF EXISTS (SELECT 1 FROM com_nalet_katalog_items
        WHERE library_id IS NULL AND com_nalet_katalog_library_kind(type) = wanted) THEN
      place := com_nalet_katalog_first_library(wanted);
      UPDATE com_nalet_katalog_items SET library_id = place
        WHERE library_id IS NULL AND com_nalet_katalog_library_kind(type) = wanted;
    END IF;
  END LOOP;
END $$;
