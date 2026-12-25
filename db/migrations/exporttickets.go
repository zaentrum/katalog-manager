package migrations

import _ "embed"

// ExportTickets is 079_export_tickets.sql: the tickets that start an export's
// download.
//
//go:embed 079_export_tickets.sql
var ExportTickets string
