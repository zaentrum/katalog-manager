-- 086_removed_marks.sql — the marks a person removed (idempotent).
--
-- An admin says that a title has no mark of a kind ("no intro here"). A row is
-- that: no writer of marks adds one of the kind to the title while the row is
-- there. It is kept apart from com_nalet_katalog_mediasegments, which readers
-- take as the title's marks.
--   item_id   the title, with which the row goes;
--   kind      intro, recap, credits or preview.
--
-- It rewrites no row. A katalog-manager from before the migration does not know
-- the table and leaves it as it is.
--
-- What a role may do to the items it may do to this table, as in 070.
--
-- Lowercase identifiers, like every com_nalet_katalog_* table.

CREATE TABLE IF NOT EXISTS com_nalet_katalog_removedmarks (
  item_id VARCHAR(36) NOT NULL
    CONSTRAINT fk_removedmarks_item REFERENCES com_nalet_katalog_items (id) ON DELETE CASCADE,
  kind VARCHAR(10) NOT NULL
    CONSTRAINT ck_removedmarks_kind CHECK (kind IN ('intro', 'recap', 'credits', 'preview')),
  createdat TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (item_id, kind));

DO $$
DECLARE r record;
BEGIN
  FOR r IN SELECT DISTINCT a.privilege_type AS may,
      CASE WHEN a.grantee = 0 THEN 'PUBLIC' ELSE a.grantee::regrole::text END AS who
    FROM pg_class c, LATERAL aclexplode(COALESCE(c.relacl, acldefault('r', c.relowner))) a
    WHERE c.oid = 'com_nalet_katalog_items'::regclass AND a.privilege_type IN ('SELECT', 'INSERT', 'UPDATE', 'DELETE')
      AND a.grantee <> (SELECT t.relowner FROM pg_class t WHERE t.oid = 'com_nalet_katalog_removedmarks'::regclass) LOOP
    EXECUTE format('GRANT %s ON com_nalet_katalog_removedmarks TO %s', r.may, r.who);
  END LOOP;
END $$;
