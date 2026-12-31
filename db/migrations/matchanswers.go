package migrations

import _ "embed"

// MatchAnswers is 094_match_answers.sql: what an admin answered to a title's
// match, and whether that still says something.
//
//go:embed 094_match_answers.sql
var MatchAnswers string
