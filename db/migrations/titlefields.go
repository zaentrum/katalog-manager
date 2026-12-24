package migrations

import _ "embed"

// TitleFields is 076_title_fields.sql: a title's original title, where its
// texts and genres come from, and what a lock keeps by hand. The service
// applies it at startup (store.EnsureTitleFields).
//
//go:embed 076_title_fields.sql
var TitleFields string
