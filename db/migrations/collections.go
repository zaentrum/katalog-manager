package migrations

import _ "embed"

// Collections is 070_collections.sql: the catalog's collections, their titles
// and their pictures.
//
//go:embed 070_collections.sql
var Collections string
