package migrations

import _ "embed"

// LibraryWatches is 068_library_watches.sql: whether the folders of a library
// are watched, since when, and why not. The service applies it at startup
// (store.EnsureLibraryWatches).
//
//go:embed 068_library_watches.sql
var LibraryWatches string
