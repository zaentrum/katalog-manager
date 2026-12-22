package scanner

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"unicode"
)

// logf writes one line to the log, whatever the names in it hold: a file's name
// may have a line break, and what follows it is no line of the service's own.
func logf(format string, args ...any) { log.Print(oneLine(fmt.Sprintf(format, args...))) }

// oneLine is s with its control characters written as Go writes them.
func oneLine(s string) string {
	if !strings.ContainsFunc(s, unicode.IsControl) {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		if unicode.IsControl(r) {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}
