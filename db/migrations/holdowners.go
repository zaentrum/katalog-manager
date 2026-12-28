package migrations

import _ "embed"

// HoldOwners is 082_hold_owners.sql: who set a hold on a title's originals.
//
//go:embed 082_hold_owners.sql
var HoldOwners string
