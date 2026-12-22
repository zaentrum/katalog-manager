package migrations

import _ "embed"

// SourceFolders is 065_source_folders.sql: the library folder each original
// was taken in from. The service applies it at startup
// (store.EnsureSourceFolders).
//
//go:embed 065_source_folders.sql
var SourceFolders string
