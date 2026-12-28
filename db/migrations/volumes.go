package migrations

import _ "embed"

// Volumes is 083_volumes.sql: where katalog-manager has each volume mounted.
//
//go:embed 083_volumes.sql
var Volumes string
