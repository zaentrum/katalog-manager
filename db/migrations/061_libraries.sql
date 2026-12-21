-- 061_libraries.sql — the catalog's libraries, their folders, and each title's library (idempotent).
--
-- A library is a named part of the catalog: movies or shows, with the folders
-- its files arrive in. A movie belongs to a movies library; a series, its
-- seasons and its episodes to one shows library; an item of another type to
-- none.
--   com_nalet_katalog_libraries       a library. Its id is what a token names:
--                                     given when it is made, never changed,
--                                     and never given again, so a deleted
--                                     library keeps its row (deletedat);
--   com_nalet_katalog_libraryfolders  a folder of a library, a volume and a
--                                     path inside it, and what the last scan
--                                     found of it (reachable; null: not
--                                     scanned yet). The default folder
--                                     (isdefault) is the one the service scans
--                                     of itself, which its environment and
--                                     library.layout name; so its row holds
--                                     no path, which could only fall behind;
--   com_nalet_katalog_items.library_id  the library of a title.
--
-- The library that has the default folder is the first of its kind.
-- com_nalet_katalog_first_library(kind) answers it, and makes it when there
-- is none: "Movies" (movies) or "Shows" (shows), or with the next free number
-- ("Movies 2", movies-2), its scan mode and interval those of the other first
-- library. Without one it is watch, and manual on a catalog whose titles have
-- no library yet: one from before this migration, scanned only when asked.
--
-- A title gets its library as it is made, by a trigger, whoever writes it, a
-- service from before this migration running beside this one too: a season or
-- an episode its parent's; any other the one its writer gives, if that is of
-- its kind, else the first of its kind. A title given another type or parent
-- is placed again. library_id is no part of what a projection shows, so
-- giving a title its library does not mark it (041).
--
-- What a role may do to the items it may do to these two tables: the read
-- side's role reads them, whatever its name.
--
-- The titles the catalog holds already get their library in 062, in a
-- transaction of its own: this one adds a column to the items, which keeps
-- their readers out until it commits, and so does nothing that takes long.
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_libraries (
  id VARCHAR(32) NOT NULL PRIMARY KEY CONSTRAINT libraries_id CHECK (id ~ '^[a-z][a-z0-9-]*$'),
  name VARCHAR(60) NOT NULL CONSTRAINT libraries_name CHECK (btrim(name) <> ''),
  kind VARCHAR(10) NOT NULL CONSTRAINT libraries_kind CHECK (kind IN ('movies', 'shows')),
  scanmode VARCHAR(10) NOT NULL DEFAULT 'watch'
    CONSTRAINT libraries_scanmode CHECK (scanmode IN ('watch', 'schedule', 'manual')),
  scaninterval INTEGER NOT NULL DEFAULT 60 CONSTRAINT libraries_scaninterval CHECK (scaninterval BETWEEN 1 AND 10080),
  createdat TIMESTAMPTZ NOT NULL DEFAULT now(), createdby VARCHAR(255),
  modifiedat TIMESTAMPTZ NOT NULL DEFAULT now(), modifiedby VARCHAR(255),
  deletedat TIMESTAMPTZ);
CREATE UNIQUE INDEX IF NOT EXISTS idx_libraries_name ON com_nalet_katalog_libraries (lower(name)) WHERE deletedat IS NULL;

CREATE TABLE IF NOT EXISTS com_nalet_katalog_libraryfolders (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  library_id VARCHAR(32) NOT NULL REFERENCES com_nalet_katalog_libraries (id),
  volume VARCHAR(30), path VARCHAR(2048),
  isdefault BOOLEAN NOT NULL DEFAULT false,
  reachable BOOLEAN, unreachablesince TIMESTAMPTZ, unreachablereason VARCHAR(500),
  createdat TIMESTAMPTZ NOT NULL DEFAULT now(), createdby VARCHAR(255),
  CONSTRAINT libraryfolders_place CHECK (isdefault OR (volume IS NOT NULL AND path IS NOT NULL)));
CREATE INDEX IF NOT EXISTS idx_libraryfolders_library ON com_nalet_katalog_libraryfolders (library_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_libraryfolders_default ON com_nalet_katalog_libraryfolders (library_id) WHERE isdefault;

ALTER TABLE com_nalet_katalog_items ADD COLUMN IF NOT EXISTS library_id VARCHAR(32);
CREATE INDEX IF NOT EXISTS idx_items_library ON com_nalet_katalog_items (library_id);

-- The kind of library an item of the type belongs to; null: to none.
CREATE OR REPLACE FUNCTION com_nalet_katalog_library_kind(itemtype text) RETURNS text
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE lower(btrim(itemtype)) WHEN 'movie' THEN 'movies'
    WHEN 'series' THEN 'shows' WHEN 'season' THEN 'shows' WHEN 'episode' THEN 'shows' END
$$;

-- The first library of the kind, made when there is none. Two that find none
-- at once make one: the second waits for the first to commit, and finds its.
CREATE OR REPLACE FUNCTION com_nalet_katalog_first_library(wanted text) RETURNS varchar
LANGUAGE plpgsql AS $$
DECLARE
  answer varchar;
  mode varchar;
  every integer;
  suffix integer := 1;
  newid varchar;
  newname varchar;
BEGIN
  IF wanted IS NULL OR wanted NOT IN ('movies', 'shows') THEN
    RAISE EXCEPTION 'no kind of library: %', wanted;
  END IF;
  FOR attempt IN 1..2 LOOP
    SELECT l.id INTO answer FROM com_nalet_katalog_libraries l
      JOIN com_nalet_katalog_libraryfolders f ON f.library_id = l.id AND f.isdefault
      WHERE l.kind = wanted AND l.deletedat IS NULL ORDER BY l.createdat, l.id LIMIT 1;
    IF answer IS NOT NULL THEN
      RETURN answer;
    END IF;
    IF attempt = 1 THEN
      PERFORM pg_advisory_xact_lock(hashtext('katalog-libraries/' || current_schema()));
    END IF;
  END LOOP;

  SELECT l.scanmode, l.scaninterval INTO mode, every FROM com_nalet_katalog_libraries l
    JOIN com_nalet_katalog_libraryfolders f ON f.library_id = l.id AND f.isdefault
    WHERE l.deletedat IS NULL ORDER BY l.createdat, l.id LIMIT 1;
  IF mode IS NULL THEN
    every := 60;
    mode := CASE WHEN EXISTS (SELECT 1 FROM com_nalet_katalog_items i
      WHERE i.library_id IS NULL AND com_nalet_katalog_library_kind(i.type) IS NOT NULL) THEN 'manual' ELSE 'watch' END;
  END IF;

  LOOP
    newid := wanted || CASE WHEN suffix > 1 THEN '-' || suffix ELSE '' END;
    newname := initcap(wanted) || CASE WHEN suffix > 1 THEN ' ' || suffix ELSE '' END;
    EXIT WHEN NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries l
      WHERE l.id = newid OR (l.deletedat IS NULL AND lower(l.name) = lower(newname)));
    suffix := suffix + 1;
  END LOOP;
  INSERT INTO com_nalet_katalog_libraries (id, name, kind, scanmode, scaninterval, createdby, modifiedby)
    VALUES (newid, newname, wanted, mode, every, 'katalog-manager', 'katalog-manager');
  INSERT INTO com_nalet_katalog_libraryfolders (id, library_id, isdefault, createdby)
    VALUES (gen_random_uuid()::varchar, newid, true, 'katalog-manager');
  RETURN newid;
END $$;

-- The library of a title made, or given another type or parent.
CREATE OR REPLACE FUNCTION com_nalet_katalog_item_placed() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
  wanted text := com_nalet_katalog_library_kind(NEW.type);
  parents varchar;
BEGIN
  IF wanted IS NULL THEN
    NEW.library_id := NULL;
    RETURN NEW;
  END IF;
  IF NEW.parent_id IS NOT NULL AND lower(btrim(NEW.type)) IN ('season', 'episode') THEN
    SELECT l.id INTO parents FROM com_nalet_katalog_items p
      JOIN com_nalet_katalog_libraries l ON l.id = p.library_id AND l.kind = wanted AND l.deletedat IS NULL
      WHERE p.id = NEW.parent_id;
    IF parents IS NOT NULL THEN
      NEW.library_id := parents;
      RETURN NEW;
    END IF;
  END IF;
  IF NEW.library_id IS NULL OR NOT EXISTS (SELECT 1 FROM com_nalet_katalog_libraries l
      WHERE l.id = NEW.library_id AND l.kind = wanted AND l.deletedat IS NULL) THEN
    NEW.library_id := com_nalet_katalog_first_library(wanted);
  END IF;
  RETURN NEW;
END $$;

DROP TRIGGER IF EXISTS item_placed ON com_nalet_katalog_items;
CREATE TRIGGER item_placed BEFORE INSERT ON com_nalet_katalog_items
  FOR EACH ROW EXECUTE FUNCTION com_nalet_katalog_item_placed();
DROP TRIGGER IF EXISTS item_placed_again ON com_nalet_katalog_items;
CREATE TRIGGER item_placed_again BEFORE UPDATE OF type, parent_id ON com_nalet_katalog_items
  FOR EACH ROW WHEN (OLD.type IS DISTINCT FROM NEW.type OR OLD.parent_id IS DISTINCT FROM NEW.parent_id)
  EXECUTE FUNCTION com_nalet_katalog_item_placed();

-- Each role's rights on the items, on the two tables too.
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_libraries'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_libraries, com_nalet_katalog_libraryfolders TO %s', r.may, r.who);
  END LOOP;
END $$;
