package migrations

import _ "embed"

// WrongCounts is 095_wrong_counts.sql: how many people say that a title is
// another one than its match, and which match that was said of.
//
//go:embed 095_wrong_counts.sql
var WrongCounts string
