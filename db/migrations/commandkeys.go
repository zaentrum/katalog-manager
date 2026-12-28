package migrations

import _ "embed"

// CommandKeys is 081_command_keys.sql: the keys of the calls of commands,
// each with its first answer.
//
//go:embed 081_command_keys.sql
var CommandKeys string
