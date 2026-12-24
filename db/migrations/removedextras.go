package migrations

import _ "embed"

// RemovedExtras is 077_removed_extras.sql: the extras that left the catalog
// with their title, by which what is left of them on disk is told, and the
// removals that asked for the packages to go.
//
//go:embed 077_removed_extras.sql
var RemovedExtras string
