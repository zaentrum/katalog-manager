package migrations

import _ "embed"

// StorageMoves is 085_storage_moves.sql: the titles that move to another
// storage.
//
//go:embed 085_storage_moves.sql
var StorageMoves string
