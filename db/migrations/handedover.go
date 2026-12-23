package migrations

import _ "embed"

// HandedOverIdentity is 073_handed_over_identity.sql: where a title's
// reference ids, its name and its place come from.
//
//go:embed 073_handed_over_identity.sql
var HandedOverIdentity string
