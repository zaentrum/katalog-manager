package querylimit

import (
	"errors"
	"strconv"
	"strings"
	"text/scanner"
)

// A document is read here before the query library reads it, for what the
// library has no setting for: how many selections it asks for once its
// fragments are spread, how deep it goes counted at every place a fragment is
// spread, and which kind of operation would run. It is read with the scanner
// the library reads it with (text/scanner, in the same mode, commas and #
// comments skipped alike), so both see the same tokens.

type selection struct {
	spread string       // a fragment spread: the fragment's name
	sub    []*selection // a field's or an inline fragment's selections
	field  bool
	name   string // a field's name, not its alias
}

type operation struct {
	kind, name string
	sels       []*selection
}

type document struct {
	ops       []operation
	fragments map[string][]*selection // the first of a name, as the library takes it
	names     []string                // the fragments, as they are defined
	wide      []int                   // where the whole numbers end that no Int holds
}

// floats is the query with each whole number no Int holds written as a Float,
// which is all it can be: the library panics on one, also where a Float is
// wanted (a file's size over 2 GB), and answers that a panic occurred.
func (d *document) floats(query string) string {
	var b strings.Builder
	from := 0
	for _, end := range d.wide {
		b.WriteString(query[from:end] + ".0")
		from = end
	}
	return b.String() + query[from:]
}

var errUnread = errors.New("not a document")

type reader struct {
	query string
	sc    scanner.Scanner
	next  rune
	wide  []int
	block int // where the last block string ends
}

// blockString notes where the block string that begins at the token read ends,
// which is an empty string to the scanner with a quote behind it: at the first
// three quotes no backslash stands before. The library knows none as a value and
// reads what is in it token by token, and so it is counted; but it is text.
func (r *reader) blockString() {
	begins := r.sc.Position.Offset
	if begins < r.block || r.sc.TokenText() != `""` || r.sc.Peek() != '"' {
		return
	}
	for at := begins + 3; ; {
		n := strings.Index(r.query[at:], `"""`)
		if n < 0 {
			r.block = len(r.query)
			return
		}
		if at += n; r.query[at-1] != '\\' {
			r.block = at + 3
			return
		}
		at += 3
	}
}

// number keeps where the number that was read ends, when it is a whole one no
// Int holds and lies in no block string; minus says that a minus sign stands
// before it.
func (r *reader) number(minus bool) {
	if r.sc.Position.Offset < r.block {
		return
	}
	text := r.sc.TokenText()
	if strings.Trim(text, "0123456789") != "" {
		return // written in another way, as 0x10, and no number of GraphQL's
	}
	if minus {
		text = "-" + text
	}
	if _, err := strconv.ParseInt(text, 10, 32); err != nil {
		r.wide = append(r.wide, r.sc.Position.Offset+len(r.sc.TokenText()))
	}
}

func parse(query string) (doc *document, err error) {
	r := &reader{query: query}
	r.sc.Init(strings.NewReader(query))
	r.sc.Mode = scanner.ScanIdents | scanner.ScanInts | scanner.ScanFloats | scanner.ScanStrings
	r.sc.Error = func(*scanner.Scanner, string) { panic(errUnread) }
	defer func() {
		if p := recover(); p != nil {
			if p != errUnread {
				panic(p)
			}
			doc, err = nil, errUnread
		}
	}()
	doc = r.document()
	doc.wide = r.wide
	return doc, nil
}

// advance reads the next token that means something.
func (r *reader) advance() {
	for {
		minus := r.next == '-'
		r.next = r.sc.Scan()
		switch r.next {
		case scanner.String:
			r.blockString()
		case scanner.Int:
			r.number(minus)
		case ',':
			continue
		case '#':
			if r.sc.Peek() == ' ' {
				r.sc.Next()
			}
			for {
				if c := r.sc.Next(); c == '\r' || c == '\n' || c == scanner.EOF {
					break
				}
			}
			continue
		}
		return
	}
}

func (r *reader) take(want rune) {
	if r.next != want {
		panic(errUnread)
	}
	r.advance()
}

func (r *reader) ident() string {
	s := r.sc.TokenText()
	r.take(scanner.Ident)
	return s
}

func (r *reader) document() *document {
	d := &document{fragments: map[string][]*selection{}}
	r.advance()
	for r.next != scanner.EOF {
		if r.next == '{' {
			d.ops = append(d.ops, operation{kind: "query", sels: r.selectionSet()})
			continue
		}
		switch word := r.ident(); word {
		case "query", "mutation", "subscription":
			op := operation{kind: word}
			if r.next == scanner.Ident {
				op.name = r.ident()
			}
			if r.next == '(' {
				r.parens()
			}
			r.directives()
			op.sels = r.selectionSet()
			d.ops = append(d.ops, op)
		case "fragment":
			name := r.ident()
			if r.ident() != "on" {
				panic(errUnread)
			}
			r.ident()
			r.directives()
			sels := r.selectionSet()
			if _, ok := d.fragments[name]; !ok {
				d.fragments[name] = sels
				d.names = append(d.names, name)
			}
		default:
			panic(errUnread)
		}
	}
	return d
}

// parens reads past a list of arguments or of variables, from its "(" to the
// ")" that closes it.
func (r *reader) parens() {
	open := 0
	for {
		switch r.next {
		case '(':
			open++
		case ')':
			open--
		case scanner.EOF:
			panic(errUnread)
		case '$':
			// A variable may be preceded by a description in triple quotes,
			// which the library reads rune by rune, so a ")" in it closes
			// nothing.
			r.advance()
			if r.next == scanner.String && r.sc.Peek() == '"' {
				r.tripleQuoted()
			}
			continue
		}
		r.advance()
		if open == 0 {
			return
		}
	}
}

func (r *reader) tripleQuoted() {
	if r.sc.Next() != '"' {
		panic(errUnread)
	}
	for quotes := 0; quotes < 3; {
		switch r.sc.Next() {
		case '"':
			quotes++
		case scanner.EOF:
			panic(errUnread)
		default:
			quotes = 0
		}
	}
	r.advance()
}

func (r *reader) directives() {
	for r.next == '@' {
		r.advance()
		r.ident()
		if r.next == '(' {
			r.parens()
		}
	}
}

// selectionSet recurses once per "{", which the limit on the query's length
// keeps to a depth the stack holds.
func (r *reader) selectionSet() []*selection {
	var sels []*selection
	r.take('{')
	for r.next != '}' {
		sels = append(sels, r.selection())
	}
	r.take('}')
	return sels
}

func (r *reader) selection() *selection {
	if r.next == '.' {
		r.take('.')
		r.take('.')
		r.take('.')
		if r.next == scanner.Ident {
			if name := r.ident(); name != "on" {
				r.directives()
				return &selection{spread: name}
			}
			r.ident()
		}
		r.directives()
		return &selection{sub: r.selectionSet()}
	}
	s := &selection{field: true}
	s.name = r.ident()
	if r.next == ':' {
		r.advance()
		s.name = r.ident()
	}
	if r.next == '(' {
		r.parens()
	}
	r.directives()
	if r.next == '{' {
		s.sub = r.selectionSet()
	}
	return s
}

// selected is the operation a request with operationName runs, as the library
// picks it; nil when it would run none.
func (d *document) selected(operationName string) *operation {
	if operationName == "" {
		if len(d.ops) != 1 {
			return nil
		}
		return &d.ops[0]
	}
	for i := range d.ops {
		if d.ops[i].name == operationName {
			return &d.ops[i]
		}
	}
	return nil
}

// extent is how much a list of selections asks for once every fragment is
// spread where it is named: how many selections, and how many fields deep.
type extent struct{ selections, depth int }

// measure is the extent of the whole document: every operation, and every
// fragment none of them spreads, which the library checks all the same. No
// count goes past most, so fragments that double at every step are counted in
// no more time than the document takes to read. A fragment that spreads
// itself counts once: the library refuses such a document.
func (d *document) measure(most int) extent {
	known := map[string]extent{}
	spreading := map[string]bool{}
	add := func(a, b int) int {
		if a > most-b {
			return most + 1
		}
		return a + b
	}
	var of func(sels []*selection) extent
	fragment := func(name string) extent {
		if e, ok := known[name]; ok {
			return e
		}
		sels, ok := d.fragments[name]
		if !ok || spreading[name] {
			return extent{}
		}
		spreading[name] = true
		e := of(sels)
		delete(spreading, name)
		known[name] = e
		return e
	}
	of = func(sels []*selection) (e extent) {
		for _, s := range sels {
			var under extent
			if s.spread != "" {
				under = fragment(s.spread)
			} else {
				under = of(s.sub)
			}
			e.selections = add(e.selections, add(1, under.selections))
			if s.field {
				under.depth++
			}
			e.depth = max(e.depth, under.depth)
		}
		return e
	}
	var whole extent
	with := func(e extent) {
		whole.selections = add(whole.selections, e.selections)
		whole.depth = max(whole.depth, e.depth)
	}
	for _, op := range d.ops {
		with(of(op.sels))
	}
	for _, name := range d.names {
		if _, spread := known[name]; !spread {
			with(fragment(name))
		}
	}
	return whole
}
