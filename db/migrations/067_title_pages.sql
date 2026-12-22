-- 067_title_pages.sql — what a page of the list of titles is read from
-- (idempotent).
--
-- The list (GraphQL titles) is read in one of five orders, a page at a time
-- after a cursor, and counts what it picks. The order it opens in, the newest
-- first, and the order by title have an index here: a page of either is then
-- read from the index alone, wherever in the list it starts, and not by
-- sorting every title. The other orders sort: by year for little, by a size
-- on disk because a size is summed from other tables and can't be indexed.
--
-- Each expression is the one the service orders by (internal/store/titles.go):
-- written another way, the index is not used. A title without the time it was
-- added comes last, the newest first (-infinity) as the oldest first
-- (infinity).
--
-- The indexes are built CONCURRENTLY, so that a build neither blocks the
-- catalog's writes nor rewrites the table. CREATE INDEX CONCURRENTLY cannot
-- run inside a transaction, so this file is not one: the service runs each
-- statement after a "--@index <name>" line on its own, and builds one again
-- that was cut short (internal/store/titleindexes.go). Without them the list
-- answers as with them, slower.
--
-- Apply by hand: psql -f 067_title_pages.sql (not with --single-transaction),
-- then DROP INDEX CONCURRENTLY an index that psql left invalid and run it
-- again.

--@index idx_items_title_added
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_items_title_added ON com_nalet_katalog_items
  ((COALESCE(createdat, '-infinity'::timestamp)) DESC, id);
--@index idx_items_title_order
CREATE INDEX CONCURRENTLY IF NOT EXISTS idx_items_title_order ON com_nalet_katalog_items
  ((COALESCE(NULLIF(sorttitle, ''), title) COLLATE pg_catalog."und-x-icu"), (COALESCE(createdat, 'infinity'::timestamp)), id);
