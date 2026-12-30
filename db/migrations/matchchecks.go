package migrations

import _ "embed"

// MatchChecks is 090_match_checks.sql: the table of what each match of a movie
// or a series was made by.
//
//go:embed 090_match_checks.sql
var MatchChecks string

// MatchCheckCount is 090_match_checks_count.sql: the trigger on the reference
// ids that counts the matches. It runs after MatchChecks, in a transaction of
// its own.
//
//go:embed 090_match_checks_count.sql
var MatchCheckCount string

// MatchCheckRows is 090_match_checks_rows.sql: the rows of the titles that have
// an id and none, those matched before the table first of all. It runs with
// MatchCheckCount, and again at each start.
//
//go:embed 090_match_checks_rows.sql
var MatchCheckRows string
