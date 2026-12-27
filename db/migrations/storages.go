package migrations

import _ "embed"

// Storages is 080_storages.sql: the storages titles are kept on, the storage of
// each title and the room promised on them.
//
//go:embed 080_storages.sql
var Storages string
