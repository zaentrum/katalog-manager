package csvtext

import (
	"bytes"
	"errors"
	"testing"
)

func TestCell(t *testing.T) {
	for _, formula := range []string{"=1+1", "\uff1d1+1", "+1", "-1", "@a", "\t=1", "\r=1", "\n=1"} {
		if got := Cell(formula); got != "'"+formula {
			t.Errorf("%q: %q, want a ' before it", formula, got)
		}
	}
	for _, text := range []string{"", "a", "a=1", " =1", "'=1", "a\rb", "\u00e4"} {
		if got := Cell(text); got != text {
			t.Errorf("%q: %q, want it as it is", text, got)
		}
	}
}

// Records end in CRLF, and what stands in a cell stays: a carriage return and
// a line feed, alone or together.
func TestWriter(t *testing.T) {
	var out bytes.Buffer
	w := NewWriter(&out)
	for _, record := range [][]string{{"a\rb", "c\nd", "e\r\nf"}, {`g"h`, "i,j", ""}} {
		if err := w.Write(record); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	want := "\"a\rb\",\"c\nd\",\"e\r\nf\"\r\n\"g\"\"h\",\"i,j\",\r\n"
	if out.String() != want {
		t.Errorf("%q, want %q", out.String(), want)
	}
}

type gone struct{}

func (gone) Write([]byte) (int, error) { return 0, errGone }

var errGone = errors.New("gone")

// An error in sending is answered by the Write that met it, or by Flush.
func TestWriterAnswersAnError(t *testing.T) {
	w := NewWriter(gone{})
	if err := w.Write([]string{"short"}); err != nil {
		t.Fatalf("a record that waits in the buffer: %v", err)
	}
	if err := w.Flush(); !errors.Is(err, errGone) {
		t.Errorf("Flush: %v", err)
	}
	if err := NewWriter(gone{}).Write([]string{string(make([]byte, 1<<16))}); !errors.Is(err, errGone) {
		t.Errorf("a record larger than the buffer: %v", err)
	}
}
