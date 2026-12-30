package migrations

import _ "embed"

// OtherFacts is 089_other_facts.sql: the facts of what became of an original, of
// a version's check and of a scan.
//
//go:embed 089_other_facts.sql
var OtherFacts string
