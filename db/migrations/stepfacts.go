package migrations

import _ "embed"

// StepFacts is 088_step_facts.sql: the facts of how steps end, and the
// triggers that write them.
//
//go:embed 088_step_facts.sql
var StepFacts string
