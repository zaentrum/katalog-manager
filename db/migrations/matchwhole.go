package migrations

import _ "embed"

// MatchWhole is 092_match_whole.sql: what is still to be fetched for a title's
// match, where a chapter came from, and the fact of a match.
//
//go:embed 092_match_whole.sql
var MatchWhole string
