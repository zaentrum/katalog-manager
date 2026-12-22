package migrations

import _ "embed"

// LibraryScans is 066_library_scans.sql: a scan of a library with the files it
// lists, and when a title's file was last modified and since when it is gone.
// The service applies it at startup (store.EnsureLibraryScans).
//
//go:embed 066_library_scans.sql
var LibraryScans string
