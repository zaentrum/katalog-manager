package migrations

import _ "embed"

// FinishedTo is 087_finished_to.sql: where a storage's finished titles go, and
// whose order a move is.
//
//go:embed 087_finished_to.sql
var FinishedTo string
