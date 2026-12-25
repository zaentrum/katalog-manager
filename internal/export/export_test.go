package export

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// L.C17: the characters a file's name may not hold and control characters
// become a space, runs of spaces one, and the name is cut to 200 bytes, no
// character in half.
func TestL_C17_AFileName(t *testing.T) {
	for in, want := range map[string]string{
		`A/B\C:D*E?F"G<H>I|J`:          "A B C D E F G H I J",
		" one\x00\ttwo\n\n  three ":    "one two three",
		strings.Repeat("a", 250):       strings.Repeat("a", 200),
		strings.Repeat("é", 150):       strings.Repeat("é", 100),
		"a" + strings.Repeat("é", 150): "a" + strings.Repeat("é", 99),
	} {
		if got := FileName(in); got != want || !utf8.ValidString(got) || len(got) > 200 {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
