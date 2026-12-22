package migrations

import _ "embed"

// OriginalLanguage is 069_original_language.sql: the language a title was
// made in.
//
//go:embed 069_original_language.sql
var OriginalLanguage string
