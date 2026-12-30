package migrations

import _ "embed"

// MatchChecks is 090_match_checks.sql: the table of what each match of a movie
// or a series was made by.
//
//go:embed 090_match_checks.sql
var MatchChecks string

// MatchCheckRows is 090_match_checks_rows.sql: the trigger on the reference ids
// that counts the matches, and the rows of the titles matched before. It runs
// after MatchChecks, in a transaction of its own.
//
//go:embed 090_match_checks_rows.sql
var MatchCheckRows string
