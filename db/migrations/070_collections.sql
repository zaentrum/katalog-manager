-- 070_collections.sql — the catalog's collections (idempotent).
--
-- A collection is a set of movies and series that belong together, in an
-- order. It is the catalog's, and everyone sees it; it is no person's list.
--   com_nalet_katalog_collections      a collection: its name, no two the same
--                                      whatever the case of its letters; its
--                                      description; who made it (madeby:
--                                      catalog or hand); filmseries, the id of
--                                      the series of films the reference
--                                      database says its films belong to, which
--                                      one the catalog makes has and keeps when
--                                      an admin changes it, so that no second
--                                      collection is made for that series; who
--                                      made and changed it and when;
--   com_nalet_katalog_collectionitems  a title of a collection. position orders
--                                      them; a title that left the catalog
--                                      leaves a gap, so a title's place is its
--                                      rank, not its position;
--   com_nalet_katalog_collectionartwork  a collection's poster and backdrop,
--                                      one of each, and the address it was
--                                      fetched from, if it was;
--   com_nalet_katalog_collectionsdeleted  a series of films whose collection an
--                                      admin deleted, when and by whom: the
--                                      catalog makes none for it again.
--
-- A title goes from its collections as it leaves the catalog, whoever deletes
-- it, a service from before this migration too (ON DELETE CASCADE), and as it
-- is given a type that a collection does not hold (the trigger
-- item_leaves_collections): a collection holds movies and series. So a
-- collection never names a title there is not, or one it may not hold.
--
-- What a role may do to the items it may do to these tables: the read side's
-- role reads them, whatever its name.
--
-- It makes four empty tables. The references to the items and the trigger on
-- them keep the writers of the items out, not their readers, for an instant;
-- while another session holds the table the service lets it wait 3 seconds,
-- gives way and tries again (store.EnsureCollections). Set a lock_timeout when
-- applying it by hand, and apply it as one transaction
-- (psql --single-transaction).
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_collections (
  id VARCHAR(36) NOT NULL PRIMARY KEY,
  name VARCHAR(120) NOT NULL CONSTRAINT collections_name CHECK (btrim(name) <> ''),
  description VARCHAR(2000),
  madeby VARCHAR(10) NOT NULL DEFAULT 'hand' CONSTRAINT collections_madeby CHECK (madeby IN ('catalog', 'hand')),
  filmseries VARCHAR(120),
  createdat TIMESTAMPTZ NOT NULL DEFAULT now(), createdby VARCHAR(255),
  modifiedat TIMESTAMPTZ NOT NULL DEFAULT now(), modifiedby VARCHAR(255),
  CONSTRAINT collections_of_catalog CHECK (madeby = 'hand' OR filmseries IS NOT NULL));
-- A name as a search of titles compares one: lowercase whatever the database's
-- locale, and one sigma.
CREATE UNIQUE INDEX IF NOT EXISTS idx_collections_name ON com_nalet_katalog_collections
  ((translate(lower(name COLLATE pg_catalog."und-x-icu"), 'ς', 'σ')));
CREATE UNIQUE INDEX IF NOT EXISTS idx_collections_filmseries ON com_nalet_katalog_collections (filmseries)
  WHERE filmseries IS NOT NULL;

CREATE TABLE IF NOT EXISTS com_nalet_katalog_collectionitems (
  collection_id VARCHAR(36) NOT NULL
    CONSTRAINT fk_collectionitems_collection REFERENCES com_nalet_katalog_collections (id) ON DELETE CASCADE,
  item_id VARCHAR(36) NOT NULL
    CONSTRAINT fk_collectionitems_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  position INTEGER NOT NULL,
  PRIMARY KEY (collection_id, item_id));
CREATE INDEX IF NOT EXISTS idx_collectionitems_item ON com_nalet_katalog_collectionitems (item_id);
-- Every answer of a collection reads its titles in their order, from here alone.
CREATE INDEX IF NOT EXISTS idx_collectionitems_order ON com_nalet_katalog_collectionitems
  (collection_id, position, item_id);

CREATE TABLE IF NOT EXISTS com_nalet_katalog_collectionartwork (
  collection_id VARCHAR(36) NOT NULL
    CONSTRAINT fk_collectionartwork_collection REFERENCES com_nalet_katalog_collections (id) ON DELETE CASCADE,
  kind VARCHAR(20) NOT NULL CONSTRAINT collectionartwork_kind CHECK (kind IN ('poster', 'backdrop')),
  contenttype VARCHAR(80) NOT NULL,
  bytes BYTEA NOT NULL,
  url VARCHAR(2048),
  fetchedat TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (collection_id, kind));

-- The series of films whose collection an admin deleted: the catalog makes
-- none for one of them again.
CREATE TABLE IF NOT EXISTS com_nalet_katalog_collectionsdeleted (
  filmseries VARCHAR(120) NOT NULL PRIMARY KEY,
  deletedat TIMESTAMPTZ NOT NULL DEFAULT now(),
  deletedby VARCHAR(255));

-- A title that is no movie and no series any more is in no collection.
CREATE OR REPLACE FUNCTION com_nalet_katalog_item_leaves_collections() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
  DELETE FROM com_nalet_katalog_collectionitems WHERE item_id = NEW.id;
  RETURN NULL;
END $$;

CREATE OR REPLACE TRIGGER item_leaves_collections AFTER UPDATE OF type ON com_nalet_katalog_items
  FOR EACH ROW WHEN (OLD.type IS DISTINCT FROM NEW.type AND lower(btrim(NEW.type)) NOT IN ('movie', 'series'))
  EXECUTE FUNCTION com_nalet_katalog_item_leaves_collections();

-- Each role's rights on the items, on the four tables too.
DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_collections'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_collections, com_nalet_katalog_collectionitems, com_nalet_katalog_collectionartwork, com_nalet_katalog_collectionsdeleted TO %s', r.may, r.who);
  END LOOP;
END $$;
