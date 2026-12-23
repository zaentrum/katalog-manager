package migrations

import _ "embed"

// SidecarFiles is 071_sidecar_files.sql: the files beside a title that the
// catalog read, and what each gave. The service applies it at startup
// (store.EnsureSidecarFiles).
//
//go:embed 071_sidecar_files.sql
var SidecarFiles string
