// Package csvtext is how the service writes a text into a CSV that a
// spreadsheet may open.
package csvtext

import "strings"

// Cell is s as a CSV's cell: with a ' before one that begins as a
// spreadsheet's formula does (=, +, -, @, a tab, a carriage return), so that a
// spreadsheet takes it for the text it is.
func Cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}
