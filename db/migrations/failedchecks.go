package migrations

import _ "embed"

// FailedChecks is 091_failed_checks.sql: the failed check of a title's files,
// kept in the database.
//
//go:embed 091_failed_checks.sql
var FailedChecks string
