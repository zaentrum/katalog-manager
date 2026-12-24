package library

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// The values of the contract's deletion check, as its record logic reads
// them. A record's values are JSON's as Python's json gives them: an object
// (Doc), a list ([]any), text, a boolean, null, and a number (json.Number:
// an int where it is written with no point and no exponent, a float else).
// The rules' own values are Go's int64, float64, bool and string beside them.

// raised is the panic the port raises where it can't follow the record
// logic's reading of a value: whoever asks keeps the original (VersionGate).
type raised struct{ why string }

func pyRaise(format string, args ...any) { panic(raised{fmt.Sprintf(format, args...)}) }

// pyGet is d.get(key) of an object d (nil: of none).
func pyGet(d Doc, key string) any {
	v, _ := d.Get(key)
	return v
}

// pyHas is key in d.
func pyHas(d Doc, key string) bool {
	_, ok := d.Get(key)
	return ok
}

// pyDict is the record logic's gate_dict: v where it is an object, else an
// empty one.
func pyDict(v any) Doc {
	d, _ := v.(Doc)
	return d
}

// pyList is the record logic's gate_list: v where it is a list, else an
// empty one.
func pyList(v any) []any {
	l, _ := v.([]any)
	return l
}

// pyDocs are the objects of the list v, what is none left out.
func pyDocs(v any) []Doc {
	var out []Doc
	for _, x := range pyList(v) {
		if d, ok := x.(Doc); ok {
			out = append(out, d)
		}
	}
	return out
}

// pyDictsOf is map(gate_dict, v): the items of the list v, an empty object
// for each that is none.
func pyDictsOf(v any) []Doc {
	list := pyList(v)
	out := make([]Doc, len(list))
	for i, x := range list {
		out[i] = pyDict(x)
	}
	return out
}

// pyIn is v in names, of a value as given: text equal to one of them.
func pyIn(v any, names []string) bool {
	s, ok := v.(string)
	return ok && slices.Contains(names, s)
}

// pyInList is x in list, of values as given.
func pyInList(x any, list []any) bool {
	return slices.ContainsFunc(list, func(e any) bool { return pyEqual(x, e) })
}

// pyOrText is str(v or alt), as names are read.
func pyOrText(v any, alt string) string {
	if !truthy(v) {
		return alt
	}
	return pyStr(v)
}

// pyRepr is v as Python's repr() writes a value JSON gives.
func pyRepr(v any) string {
	switch x := v.(type) {
	case string:
		return pyQuote(x)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = pyRepr(e)
		}
		return "[" + strings.Join(parts, ", ") + "]"
	case Doc:
		parts := make([]string, len(x))
		for i, f := range x {
			parts[i] = pyQuote(f.Key) + ": " + pyRepr(f.Value)
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return pyStr(v)
}

// pyQuote is the text s as Python's repr() writes one.
func pyQuote(s string) string {
	q := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		q = '"'
	}
	var b strings.Builder
	b.WriteByte(q)
	for _, r := range s {
		switch {
		case r == rune(q) || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case unicode.IsPrint(r):
			b.WriteRune(r)
		case r < 0x100:
			fmt.Fprintf(&b, `\x%02x`, r)
		case r < 0x10000:
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			fmt.Fprintf(&b, `\U%08x`, r)
		}
	}
	b.WriteByte(q)
	return b.String()
}

// pyFormat is v as an f-string writes it: str(v).
func pyFormat(v any) string { return pyStr(v) }

// contractInt is v as Python's json gives an int (no bool), and whether it
// is one.
func contractInt(v any) (*big.Int, bool) {
	switch x := v.(type) {
	case json.Number:
		if strings.ContainsAny(x.String(), ".eE") {
			return nil, false
		}
		return new(big.Int).SetString(x.String(), 10)
	case int:
		return big.NewInt(int64(x)), true
	case int64:
		return big.NewInt(x), true
	}
	return nil, false
}

// contractNumber is the record logic's gate_number: v where it is a finite
// number (no boolean, no text, no whole number too large for a float), as a
// float, and whether it is one.
func contractNumber(v any) (float64, bool) {
	if n, ok := contractInt(v); ok {
		f, _ := new(big.Float).SetInt(n).Float64()
		return finite(f)
	}
	var f float64
	switch x := v.(type) {
	case json.Number:
		var err error
		if f, err = strconv.ParseFloat(x.String(), 64); err != nil && !math.IsInf(f, 0) {
			return 0, false
		}
	case float64:
		f = x
	default:
		return 0, false
	}
	return finite(f)
}

// finite is f and true, or 0 and false where f is no finite number.
func finite(f float64) (float64, bool) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// contractCount is the record logic's gate_count: v where it is a whole
// number from 0 to the largest a signed 64-bit one holds (GATE_COUNT_MAX).
func contractCount(v any) (int64, bool) { return contractCountTo(v, math.MaxInt64) }

// contractCountTo is gate_count(v, top).
func contractCountTo(v any, top int64) (int64, bool) {
	n, ok := contractInt(v)
	if !ok || n.Sign() < 0 || !n.IsInt64() || n.Int64() > top {
		return 0, false
	}
	return n.Int64(), true
}

// countOr0 is gate_count(v) or 0.
func countOr0(v any) int64 {
	n, _ := contractCount(v)
	return n
}

// contractDigits is the record logic's gate_digits: a count as a probe states
// it, a whole number or the same in digits alone, up to GATE_COUNT_MAX.
func contractDigits(v any) (int64, bool) {
	n, ok := gateDigits(v)
	if !ok || !n.IsInt64() {
		return 0, false
	}
	return n.Int64(), true
}

// pySecondsText is a text float() reads as a decimal number.
var pySecondsText = regexp.MustCompile(`^[+-]?([0-9]+\.?[0-9]*|\.[0-9]+)([eE][+-]?[0-9]+)?$`)

// contractSeconds is the record logic's gate_seconds: a time or a length as
// ffprobe gives one ("12.345000") or a record keeps one (a number), as
// seconds, and whether it is one. A text only Python's float() may read (an
// underscore between digits, the digits of another script) is a raise: a
// time this can't read is no time that isn't there.
func contractSeconds(v any) (float64, bool) {
	x, isText := v.(string)
	if !isText {
		return contractNumber(v)
	}
	// of a text of ASCII alone float() strips C's blanks, not the separators
	// str.strip() takes too
	t := strings.Trim(x, " \t\n\v\f\r")
	if strings.ContainsFunc(x, func(r rune) bool { return r > unicode.MaxASCII }) {
		t = pyStrip(x)
	}
	if !pySecondsText.MatchString(t) {
		if strings.Contains(t, "_") || strings.ContainsFunc(t, func(r rune) bool { return r > unicode.MaxASCII }) {
			pyRaise("a time is written %s", pyQuote(x))
		}
		return 0, false
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil && !math.IsInf(f, 0) {
		return 0, false
	}
	return finite(f)
}

// pyRound3 is Python's round(x, 3) of a float: the float nearest x rounded
// to three decimals (ties to even, of the exact binary value).
func pyRound3(x float64) float64 {
	f, err := strconv.ParseFloat(strconv.FormatFloat(x, 'f', 3, 64), 64)
	if err != nil {
		return x
	}
	return f
}

// cmpCount compares the count n with the float f exactly, as Python compares
// an int and a float.
func cmpCount(n int64, f float64) int {
	if n > -1<<53 && n < 1<<53 {
		switch x := float64(n); {
		case x < f:
			return -1
		case x > f:
			return 1
		}
		return 0
	}
	return new(big.Rat).SetInt64(n).Cmp(new(big.Rat).SetFloat64(f))
}

// contractSame is the record logic's gate_same: whether two values of records
// are one, of the same JSON type and equal all the way down (1 is not true,
// nor 1.0).
func contractSame(a, b any) bool { return contractDump(a) == contractDump(b) }

// contractDump is a text two values share only where Python's json.dumps
// with its keys sorted writes them alike.
func contractDump(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case string:
		return strconv.Quote(x)
	case []string:
		list := make([]any, len(x))
		for i, s := range x {
			list[i] = s
		}
		return contractDump(list)
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = contractDump(e)
		}
		return "[" + strings.Join(parts, ",") + "]"
	case Doc:
		fields := slices.Clone(x)
		sort.SliceStable(fields, func(i, j int) bool { return fields[i].Key < fields[j].Key })
		parts := make([]string, len(fields))
		for i, f := range fields {
			parts[i] = strconv.Quote(f.Key) + ":" + contractDump(f.Value)
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	if n, ok := contractInt(v); ok {
		return n.String()
	}
	if f, ok := contractNumber(v); ok {
		return "f" + strconv.FormatFloat(f, 'g', -1, 64)
	}
	pyRaise("a value of a record can't be compared")
	return ""
}

// contractSum is sum(items) of floats: added one after the other, each sum
// rounded.
func contractSum(items []float64) float64 {
	s := 0.0
	for _, x := range items {
		s += x
	}
	return s
}

// pyNum is a number the picture's shape is computed with, an int or a float
// as Python has it: an int is exact, a float a double.
type pyNum struct {
	whole *big.Int // nil: a float
	f     float64
}

func pyWhole(n int64) *pyNum { return &pyNum{whole: big.NewInt(n)} }

// float is the number as a float.
func (n pyNum) float() float64 {
	if n.whole == nil {
		return n.f
	}
	f, _ := new(big.Float).SetInt(n.whole).Float64()
	return f
}

// plus is n + k.
func (n pyNum) plus(k int64) pyNum {
	if n.whole == nil {
		return pyNum{f: n.f + float64(k)}
	}
	return pyNum{whole: new(big.Int).Add(n.whole, big.NewInt(k))}
}

// add is n + m.
func (n pyNum) add(m pyNum) pyNum {
	if n.whole == nil || m.whole == nil {
		return pyNum{f: n.float() + m.float()}
	}
	return pyNum{whole: new(big.Int).Add(n.whole, m.whole)}
}

// minus is n - m.
func (n pyNum) minus(m pyNum) pyNum {
	if n.whole == nil || m.whole == nil {
		return pyNum{f: n.float() - m.float()}
	}
	return pyNum{whole: new(big.Int).Sub(n.whole, m.whole)}
}

// times is n * m, a float product rounded.
func (n pyNum) times(m pyNum) pyNum {
	if n.whole == nil || m.whole == nil {
		return pyNum{f: float64(n.float() * m.float())}
	}
	return pyNum{whole: new(big.Int).Mul(n.whole, m.whole)}
}

// exact is the number's value.
func (n pyNum) exact() *big.Rat {
	if n.whole == nil {
		if math.IsInf(n.f, 0) || math.IsNaN(n.f) {
			pyRaise("a picture's size is past what a number holds")
		}
		return new(big.Rat).SetFloat64(n.f)
	}
	return new(big.Rat).SetInt(n.whole)
}

// over reports whether n > m.
func (n pyNum) over(m pyNum) bool { return n.exact().Cmp(m.exact()) > 0 }

// text is the number as an f-string writes it, None of none.
func (n *pyNum) text() string {
	switch {
	case n == nil:
		return "None"
	case n.whole != nil:
		return n.whole.String()
	}
	return pyStr(n.f)
}
