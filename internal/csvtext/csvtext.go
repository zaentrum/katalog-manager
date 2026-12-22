// Package csvtext is how the service writes a text into a CSV that a
// spreadsheet may open.
package csvtext

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"io"
	"strings"
	"unicode/utf8"
)

// formulaStarts is what a spreadsheet takes a formula to begin with: =, its
// full-width form, +, -, @, a tab, a carriage return and a line feed.
const formulaStarts = "=\uff1d+-@\t\r\n"

// Cell is s as a CSV's cell: with a ' before one that begins as a
// spreadsheet's formula does (formulaStarts), so that a spreadsheet takes it
// for the text it is.
func Cell(s string) string {
	if first, _ := utf8.DecodeRuneInString(s); strings.ContainsRune(formulaStarts, first) {
		return "'" + s
	}
	return s
}

// Writer writes records that end in CRLF and keeps every cell as it is:
// encoding/csv's UseCRLF drops a carriage return that stands in a cell, so a
// record is written without it and its end made CRLF here.
type Writer struct {
	out    *bufio.Writer
	record bytes.Buffer
	csv    *csv.Writer
}

// NewWriter writes to out.
func NewWriter(out io.Writer) *Writer {
	w := &Writer{out: bufio.NewWriter(out)}
	w.csv = csv.NewWriter(&w.record)
	return w
}

// Write adds a record. It is sent on once the buffer is full, or by Flush; an
// error in sending is answered by the call that met it and by every one after.
func (w *Writer) Write(record []string) error {
	w.record.Reset()
	if err := w.csv.Write(record); err != nil {
		return err
	}
	w.csv.Flush()
	if err := w.csv.Error(); err != nil {
		return err
	}
	line := w.record.Bytes()
	if _, err := w.out.Write(line[:len(line)-1]); err != nil {
		return err
	}
	_, err := w.out.WriteString("\r\n")
	return err
}

// Flush sends on what is written.
func (w *Writer) Flush() error { return w.out.Flush() }
