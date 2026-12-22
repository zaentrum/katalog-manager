package migrations

import _ "embed"

// TitlePages is 067_title_pages.sql: the indexes a page of the list of titles
// is read from, built CONCURRENTLY. The service builds them in the background
// after startup (store.EnsureTitleIndexes).
//
//go:embed 067_title_pages.sql
var TitlePages string
