package migrations

import _ "embed"

// RemovedMarks is 086_removed_marks.sql: the kinds of marks an admin said a
// title has none of.
//
//go:embed 086_removed_marks.sql
var RemovedMarks string
