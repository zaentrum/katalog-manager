package migrations

import _ "embed"

// FileLinks is 064_file_links.sql: which file each name of a file with more
// than one is, so that the sum of what the library takes counts it once. The
// service applies it at startup (store.EnsureFileLinks).
//
//go:embed 064_file_links.sql
var FileLinks string
