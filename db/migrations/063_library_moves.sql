-- 063_library_moves.sql — what moves a title between libraries, and what the catalog refuses of it (idempotent, after 061).
--
-- With operations on libraries a title can be given another library than its
-- first. The catalog holds the rules for every writer:
--   - a library a writer names is one there is: an id no library has, or a
--     deleted one's, is refused, and so is a move into a library of the other
--     kind;
--   - a season or an episode is in its series' library. A series, or a season,
--     that changes its library takes its seasons and episodes with it, and one
--     of them given another library alone is refused at the end of the
--     statement, which may have moved all of them at once;
--   - two libraries of one kind never both have the default folder.
--
-- The function and the triggers of 061 are replaced; nothing of a title is
-- written. A title made while its series moves, or while its library is
-- deleted, waits for that and goes where it leads. A writer of a season or an
-- episode takes its series' row, then its season's, then its library's:
--   - the first two FOR NO KEY UPDATE, the lock 041 takes on the series in the
--     same statement: two that shared it first would each wait for the other;
--   - the series before the season, as a move does, which goes from the series
--     to what is in it;
--   - the library's FOR KEY SHARE, which only a delete (FOR UPDATE) keeps
--     waiting.

-- The library of a title made, given another type or parent, or given another
-- library (migration 063).
CREATE OR REPLACE FUNCTION com_nalet_katalog_item_placed() RETURNS trigger
LANGUAGE plpgsql AS $$
-- migration 063
DECLARE
  wanted text := com_nalet_katalog_library_kind(NEW.type);
  parents varchar;
  named boolean := false;
  moved boolean := false;
BEGIN
  IF wanted IS NULL THEN
    NEW.library_id := NULL;
    RETURN NEW;
  END IF;
  IF TG_OP = 'INSERT' THEN
    named := NEW.library_id IS NOT NULL;
  ELSIF NEW.library_id IS DISTINCT FROM OLD.library_id THEN
    named := NEW.library_id IS NOT NULL;
    moved := named AND OLD.library_id IS NOT NULL
      AND NEW.type IS NOT DISTINCT FROM OLD.type AND NEW.parent_id IS NOT DISTINCT FROM OLD.parent_id;
  END IF;
  IF named AND NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries l
      WHERE l.id = NEW.library_id AND l.deletedat IS NULL) THEN
    RAISE EXCEPTION 'there is no library %', NEW.library_id USING ERRCODE = 'foreign_key_violation';
  END IF;

  -- A move: the library named is of the title's kind.
  IF moved THEN
    PERFORM 1 FROM com_nalet_katalog_libraries l
      WHERE l.id = NEW.library_id AND l.kind = wanted AND l.deletedat IS NULL FOR KEY SHARE;
    IF NOT FOUND THEN
      RAISE EXCEPTION 'library % holds no %', NEW.library_id, wanted USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
  END IF;

  IF NEW.parent_id IS NOT NULL AND lower(btrim(NEW.type)) IN ('season', 'episode') THEN
    PERFORM 1 FROM com_nalet_katalog_items s WHERE s.id = (SELECT p.parent_id FROM com_nalet_katalog_items p
      WHERE p.id = NEW.parent_id AND lower(btrim(p.type)) = 'season') FOR NO KEY UPDATE;
    SELECT p.library_id INTO parents FROM com_nalet_katalog_items p WHERE p.id = NEW.parent_id FOR NO KEY UPDATE;
    IF parents IS NOT NULL THEN
      PERFORM 1 FROM com_nalet_katalog_libraries l
        WHERE l.id = parents AND l.kind = wanted AND l.deletedat IS NULL FOR KEY SHARE;
      IF FOUND THEN
        NEW.library_id := parents;
        RETURN NEW;
      END IF;
    END IF;
  END IF;
  IF NEW.library_id IS NOT NULL THEN
    PERFORM 1 FROM com_nalet_katalog_libraries l
      WHERE l.id = NEW.library_id AND l.kind = wanted AND l.deletedat IS NULL FOR KEY SHARE;
    IF FOUND THEN
      RETURN NEW;
    END IF;
  END IF;
  -- The first library of the kind: the one found may be on its way out, and
  -- is then asked for again.
  FOR attempt IN 1..2 LOOP
    NEW.library_id := com_nalet_katalog_first_library(wanted);
    PERFORM 1 FROM com_nalet_katalog_libraries l WHERE l.id = NEW.library_id AND l.deletedat IS NULL FOR KEY SHARE;
    EXIT WHEN FOUND;
  END LOOP;
  RETURN NEW;
END $$;

CREATE OR REPLACE TRIGGER item_placed_again BEFORE UPDATE OF type, parent_id, library_id ON com_nalet_katalog_items
  FOR EACH ROW WHEN (OLD.type IS DISTINCT FROM NEW.type OR OLD.parent_id IS DISTINCT FROM NEW.parent_id
    OR OLD.library_id IS DISTINCT FROM NEW.library_id)
  EXECUTE FUNCTION com_nalet_katalog_item_placed();

-- A series' or a season's seasons and episodes go where it goes; a season or
-- an episode is not left in another library than its parent's. It runs once
-- the statement that changed the row is through.
CREATE OR REPLACE FUNCTION com_nalet_katalog_item_carried() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  IF lower(btrim(NEW.type)) IN ('season', 'episode') AND NEW.parent_id IS NOT NULL AND EXISTS (
      SELECT 1 FROM com_nalet_katalog_items i
        JOIN com_nalet_katalog_items p ON p.id = i.parent_id
        JOIN com_nalet_katalog_libraries l ON l.id = p.library_id AND l.kind = 'shows' AND l.deletedat IS NULL
      WHERE i.id = NEW.id AND i.library_id IS DISTINCT FROM p.library_id) THEN
    RAISE EXCEPTION 'item % is in its series'' library, and does not leave it alone', NEW.id USING ERRCODE = 'check_violation';
  END IF;
  IF lower(btrim(NEW.type)) IN ('series', 'season') AND NEW.library_id IS NOT NULL THEN
    UPDATE com_nalet_katalog_items c SET library_id = NEW.library_id
      WHERE c.parent_id = NEW.id AND lower(btrim(c.type)) IN ('season', 'episode')
        AND c.library_id IS DISTINCT FROM NEW.library_id;
  END IF;
  RETURN NULL;
END $$;

CREATE OR REPLACE TRIGGER item_carried AFTER UPDATE ON com_nalet_katalog_items
  FOR EACH ROW WHEN (OLD.library_id IS DISTINCT FROM NEW.library_id)
  EXECUTE FUNCTION com_nalet_katalog_item_carried();

-- One library of a kind has the default folder, at most. Whoever gives it
-- waits under the lock the first library is made under.
CREATE OR REPLACE FUNCTION com_nalet_katalog_one_default_folder() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtext('katalog-libraries/' || current_schema()));
  IF EXISTS (SELECT 1 FROM com_nalet_katalog_libraries mine
      JOIN com_nalet_katalog_libraries l ON l.kind = mine.kind AND l.id <> mine.id AND l.deletedat IS NULL
      JOIN com_nalet_katalog_libraryfolders f ON f.library_id = l.id AND f.isdefault AND f.id <> NEW.id
      WHERE mine.id = NEW.library_id) THEN
    RAISE EXCEPTION 'another library of its kind has the default folder' USING ERRCODE = 'unique_violation';
  END IF;
  RETURN NEW;
END $$;

CREATE OR REPLACE TRIGGER one_default_folder
  BEFORE INSERT OR UPDATE OF isdefault, library_id ON com_nalet_katalog_libraryfolders
  FOR EACH ROW WHEN (NEW.isdefault) EXECUTE FUNCTION com_nalet_katalog_one_default_folder();
