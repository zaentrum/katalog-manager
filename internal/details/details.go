// Package details reads a title's details file (change L.C9 of the
// specification): the small XML file of the common sidecar format a household
// may keep beside a movie, a show or an episode. The file comes from outside, so
// nothing in it is trusted. It is bounded in size and depth, no entity beyond
// XML's own five is expanded and none is fetched (the decoder has no way to),
// what follows the first element is never read, and every value is held to its
// rule: one that breaks it is left out and the others are taken.
package details

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/htmlindex"
	"golang.org/x/text/encoding/unicode"
	"golang.org/x/text/transform"
)

const (
	// MaxSize is the most a details file may be: 1 MiB.
	MaxSize = 1 << 20
	// maxDepth is how deep elements may nest. No details file nests more than a
	// few levels.
	maxDepth = 64
	// maxGenres is how many genres a title takes of a file, and maxGenre the
	// length of one; maxTitle is the length of a title.
	maxGenres, maxGenre, maxTitle = 20, 80, 255
	// minYear and maxYear bound a year.
	minYear, maxYear = 1888, 2100
	// maxText is how much of one value of a single line is kept while it is
	// read: longer than any rule allows.
	maxText = 8 << 10
	// maxDescription is how many characters of a plot a title takes. The
	// catalog's search indexes a description, and PostgreSQL indexes no
	// text of more than about 1 MiB.
	maxDescription = 10_000
)

// The roots a details file may start with, by the type of title it is of.
const (
	RootMovie   = "movie"
	RootShow    = "tvshow"
	RootEpisode = "episodedetails"
)

// RootOf is the first element the details file of a title of the type typ has to
// have, "" for a type that has no details file.
func RootOf(typ string) string {
	switch typ {
	case "movie":
		return RootMovie
	case "series":
		return RootShow
	case "episode":
		return RootEpisode
	}
	return ""
}

// The fields of a title a file can give, as Gave.Fields names them.
const (
	Title         = "title"
	OriginalTitle = "originaltitle"
	Year          = "year"
	Description   = "description"
	Genres        = "genres"
	Rating        = "rating"
)

// Gave is what a details file gave: the values that kept to their rules. It is
// kept with the file's record, so that a field an admin gives back can take the
// file's value again.
type Gave struct {
	Title         string            `json:"title,omitempty"`
	OriginalTitle string            `json:"originalTitle,omitempty"`
	Year          *int32            `json:"year,omitempty"`
	Description   string            `json:"description,omitempty"`
	Genres        []string          `json:"genres,omitempty"`
	Rating        *float64          `json:"rating,omitempty"`
	IDs           map[string]string `json:"ids,omitempty"`
}

// Fields are the fields of a title g gives a value: those that enrichment may
// not change while g holds.
func (g Gave) Fields() map[string]bool {
	out := map[string]bool{}
	if g.Title != "" {
		out[Title] = true
	}
	if g.OriginalTitle != "" {
		out[OriginalTitle] = true
	}
	if g.Year != nil {
		out[Year] = true
	}
	if g.Description != "" {
		out[Description] = true
	}
	if len(g.Genres) > 0 {
		out[Genres] = true
	}
	if g.Rating != nil {
		out[Rating] = true
	}
	return out
}

// Merge is what the files give together, the first of them winning where
// several give a field; ids are merged by source.
func Merge(files ...Gave) Gave {
	var out Gave
	for _, g := range files {
		if out.Title == "" {
			out.Title = g.Title
		}
		if out.OriginalTitle == "" {
			out.OriginalTitle = g.OriginalTitle
		}
		if out.Year == nil {
			out.Year = g.Year
		}
		if out.Description == "" {
			out.Description = g.Description
		}
		if len(out.Genres) == 0 {
			out.Genres = g.Genres
		}
		if out.Rating == nil {
			out.Rating = g.Rating
		}
		for source, kept := range g.IDs {
			// A record read before an id was written as this package writes it
			// now may hold one that is none.
			id, ok := ID(source, kept)
			if _, have := out.IDs[source]; have || !ok {
				continue
			}
			if out.IDs == nil {
				out.IDs = map[string]string{}
			}
			out.IDs[source] = id
		}
	}
	return out
}

// File is a details file that could be read: its first element and what it gave.
type File struct {
	Root string
	Gave Gave
}

// ErrUnreadable is a file that breaks the rules of a details file.
var ErrUnreadable = errors.New("no details file")

// ErrPlainText is, beside ErrUnreadable, a file that is no XML at all: what it
// holds does not begin with a tag, as the note of a release under a details
// file's name does not.
var ErrPlainText = errors.New("plain text")

func unreadable(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnreadable}, args...)...)
}

// Parse reads the details file data.
func Parse(data []byte) (File, error) {
	if len(data) > MaxSize {
		return File{}, unreadable("it is more than %d bytes", MaxSize)
	}
	data, transcoded, err := text(data)
	if err != nil {
		return File{}, err
	}
	if first := bytes.TrimLeft(data, " \t\r\n"); len(first) == 0 || first[0] != '<' {
		return File{}, fmt.Errorf("%w: it is %w, not XML", ErrUnreadable, ErrPlainText)
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.CharsetReader = func(label string, r io.Reader) (io.Reader, error) {
		// Already UTF-8, whatever it says: it was turned into it, or it says
		// UTF-16 and is none, as the declaration before this could be read.
		if transcoded || wide(label) && utf8.Valid(data) {
			return r, nil
		}
		enc, err := htmlindex.Get(strings.TrimSpace(label))
		if err != nil {
			return nil, unreadable("its encoding %q is not known", label)
		}
		return transform.NewReader(r, enc.NewDecoder()), nil
	}
	r := reader{values: values{}}
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			return File{}, unreadable("it ends before its first element does")
		}
		if err != nil {
			return File{}, unreadable("%v", err)
		}
		switch t := token.(type) {
		case xml.StartElement:
			if err := r.start(t); err != nil {
				return File{}, err
			}
		case xml.CharData:
			r.chars(t)
		case xml.EndElement:
			r.end()
			if len(r.path) == 0 {
				return File{Root: r.root, Gave: r.values.gave(r.root)}, nil
			}
		}
	}
}

// wide reports whether the encoding named label writes a character in two bytes
// or more.
func wide(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	return strings.HasPrefix(l, "utf-16") || strings.HasPrefix(l, "utf16") || strings.HasPrefix(l, "ucs-2")
}

// text is data as UTF-8 where its byte order mark says it is UTF-16, without the
// mark of UTF-8; transcoded says that it was UTF-16.
func text(data []byte) ([]byte, bool, error) {
	switch {
	case bytes.HasPrefix(data, []byte{0xEF, 0xBB, 0xBF}):
		return data[3:], false, nil
	case bytes.HasPrefix(data, []byte{0, 0, 0xFE, 0xFF}), bytes.HasPrefix(data, []byte{0xFF, 0xFE, 0, 0}):
		return nil, false, unreadable("it is UTF-32")
	case bytes.HasPrefix(data, []byte{0xFF, 0xFE}), bytes.HasPrefix(data, []byte{0xFE, 0xFF}):
		out, err := unicode.UTF16(unicode.BigEndian, unicode.UseBOM).NewDecoder().Bytes(data)
		if err != nil {
			return nil, false, unreadable("it is no UTF-16: %v", err)
		}
		return out, true, nil
	}
	return data, false, nil
}

// reader keeps where the decoder is in the file, and the values it has met.
type reader struct {
	root   string
	path   []string // the open elements, the root first
	values values
	// field is the value being read, at the depth it was opened; "" none.
	field string
	depth int
	buf   strings.Builder
	// the open <rating> under <ratings>.
	rating *ratingElement
}

type ratingElement struct {
	isDefault bool
	max       float64
	value     string
}

// values are the raw values met, in the order of the file.
type values struct {
	title, originalTitle, year, premiered, aired, plot, rating []string
	genres                                                     []string
	ratings                                                    []ratingElement
	unique                                                     []uniqueID
	tmdbID, imdbID, tvdbID, id                                 []string
}

type uniqueID struct{ source, value string }

func (r *reader) start(t xml.StartElement) error {
	name := t.Name.Local
	if len(r.path) == 0 {
		switch name {
		case RootMovie, RootShow, RootEpisode:
			r.root = name
		default:
			return unreadable("its first element is <%s>", clip(name, 40))
		}
	}
	r.path = append(r.path, name)
	if len(r.path) > maxDepth {
		return unreadable("its elements nest too deep")
	}
	if r.field != "" {
		return nil // an element inside a value: its text is not the value's
	}
	switch {
	case len(r.path) == 2:
		switch name {
		case "title", "originaltitle", "year", "premiered", "aired", "plot", "genre", "rating", "tmdbid", "imdbid", "tvdbid", "id":
			r.open(name)
		case "uniqueid":
			r.open("uniqueid:" + strings.ToLower(strings.TrimSpace(attr(t, "type"))))
		}
	case len(r.path) == 3 && r.path[1] == "ratings" && name == "rating":
		max := 10.0
		if v := strings.TrimSpace(attr(t, "max")); v != "" {
			if n, ok := number(v); ok && n > 0 {
				max = n
			}
		}
		r.rating = &ratingElement{isDefault: strings.EqualFold(strings.TrimSpace(attr(t, "default")), "true"), max: max}
	case len(r.path) == 4 && r.rating != nil && name == "value":
		r.open("value")
	}
	return nil
}

// open starts reading a value at the depth the reader is at.
func (r *reader) open(field string) {
	r.field, r.depth = field, len(r.path)
	r.buf.Reset()
}

func (r *reader) chars(c xml.CharData) {
	if r.field == "" || len(r.path) != r.depth {
		return
	}
	// A plot may be long; every other value is one line, and more than maxText
	// breaks its rule anyway.
	if r.field != "plot" && r.buf.Len() > maxText {
		return
	}
	r.buf.Write(c)
}

func (r *reader) end() {
	if len(r.path) == 0 {
		return
	}
	depth := len(r.path)
	r.path = r.path[:depth-1]
	if r.field != "" && depth == r.depth {
		r.keep(r.field, r.buf.String())
		r.field = ""
	}
	if r.rating != nil && depth == 3 {
		r.values.ratings = append(r.values.ratings, *r.rating)
		r.rating = nil
	}
}

func (r *reader) keep(field, v string) {
	x := &r.values
	switch field {
	case "title":
		x.title = append(x.title, v)
	case "originaltitle":
		x.originalTitle = append(x.originalTitle, v)
	case "year":
		x.year = append(x.year, v)
	case "premiered":
		x.premiered = append(x.premiered, v)
	case "aired":
		x.aired = append(x.aired, v)
	case "plot":
		x.plot = append(x.plot, v)
	case "genre":
		x.genres = append(x.genres, v)
	case "rating":
		x.rating = append(x.rating, v)
	case "tmdbid":
		x.tmdbID = append(x.tmdbID, v)
	case "imdbid":
		x.imdbID = append(x.imdbID, v)
	case "tvdbid":
		x.tvdbID = append(x.tvdbID, v)
	case "id":
		x.id = append(x.id, v)
	case "value":
		if r.rating != nil && r.rating.value == "" {
			r.rating.value = v
		}
	default:
		if source, ok := strings.CutPrefix(field, "uniqueid:"); ok {
			x.unique = append(x.unique, uniqueID{source, v})
		}
	}
}

// gave is the values that keep to their rules, the first of each that does.
func (x values) gave(root string) Gave {
	var g Gave
	g.Title = firstName(x.title, maxTitle)
	g.OriginalTitle = firstName(x.originalTitle, maxTitle)
	for _, v := range x.year {
		if y, ok := year(strings.TrimSpace(v)); ok {
			g.Year = &y
			break
		}
	}
	if g.Year == nil {
		dates := x.premiered
		if root == RootEpisode {
			dates = x.aired
		}
		for _, v := range dates {
			if v = strings.TrimSpace(v); len(v) >= 4 {
				if y, ok := year(v[:4]); ok {
					g.Year = &y
					break
				}
			}
		}
	}
	for _, v := range x.plot {
		if p := strings.TrimSpace(strings.ReplaceAll(clean(v), "\r\n", "\n")); p != "" {
			if utf8.RuneCountInString(p) > maxDescription {
				p = strings.TrimSpace(string([]rune(p)[:maxDescription]))
			}
			g.Description = p
			break
		}
	}
	seen := map[string]bool{}
	for _, v := range x.genres {
		if n := name(v); n != "" && utf8.RuneCountInString(n) <= maxGenre && !seen[n] && len(g.Genres) < maxGenres {
			seen[n] = true
			g.Genres = append(g.Genres, n)
		}
	}
	g.Rating = x.ratingValue()
	g.IDs = x.ids()
	return g
}

// ratingValue is the rating: <rating> when it holds a number; else the rating of
// <ratings> marked as the default, else the first, on a scale of 10. A rating of
// 0 is none: programs write it for a title nobody has rated.
func (x values) ratingValue() *float64 {
	for _, v := range x.rating {
		if n, ok := number(strings.TrimSpace(v)); ok && math.Round(n*10) > 0 {
			return score(n)
		}
	}
	var chosen *ratingElement
	for i := range x.ratings {
		if x.ratings[i].isDefault {
			chosen = &x.ratings[i]
			break
		}
	}
	if chosen == nil && len(x.ratings) > 0 {
		chosen = &x.ratings[0]
	}
	if chosen == nil {
		return nil
	}
	n, ok := number(strings.TrimSpace(chosen.value))
	if !ok {
		return nil
	}
	return score(n * 10 / chosen.max)
}

// score is n to one decimal, nil when it is not above 0 and at most 10.
func score(n float64) *float64 {
	if !(n >= 0 && n <= 10) {
		return nil
	}
	if n = math.Round(n*10) / 10; n == 0 {
		return nil
	}
	return &n
}

var (
	plainNumber = regexp.MustCompile(`^(\d{1,12}(\.\d{0,12})?|\.\d{1,12})$`)
	digits      = regexp.MustCompile(`^\d{1,18}$`)
	imdbID      = regexp.MustCompile(`^tt\d{1,18}$`)
)

// number reads a plain decimal number, without a sign, an exponent or a name
// such as NaN.
func number(s string) (float64, bool) {
	if !plainNumber.MatchString(s) {
		return 0, false
	}
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil
}

// ID is v as the id of the reference database source (tmdb, imdb or tvdb) is
// written, and whether it is one: an IMDb id is "tt" and digits, the others are
// a number, without its leading zeros. An id of zeros alone is none.
func ID(source, v string) (string, bool) {
	v = strings.TrimSpace(v)
	if source == "imdb" {
		return v, imdbID.MatchString(v) && strings.Trim(v[2:], "0") != ""
	}
	if !digits.MatchString(v) {
		return "", false
	}
	v = strings.TrimLeft(v, "0")
	return v, v != ""
}

// ids are the reference databases' ids: each <uniqueid> of a type tmdb, imdb or
// tvdb; else <tmdbid>, <imdbid>, <tvdbid>, and <id> when it is an IMDb id.
func (x values) ids() map[string]string {
	out := map[string]string{}
	set := func(source, v string) {
		if _, ok := out[source]; ok {
			return
		}
		if id, ok := ID(source, v); ok {
			out[source] = id
		}
	}
	for _, u := range x.unique {
		switch u.source {
		case "tmdb", "imdb", "tvdb":
			set(u.source, u.value)
		}
	}
	for source, older := range map[string][]string{"tmdb": x.tmdbID, "imdb": x.imdbID, "tvdb": x.tvdbID} {
		for _, v := range older {
			set(source, v)
		}
	}
	for _, v := range x.id {
		set("imdb", v)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// year is s as a year within its bounds.
func year(s string) (int32, bool) {
	if len(s) != 4 || !digits.MatchString(s) {
		return 0, false
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < minYear || n > maxYear {
		return 0, false
	}
	return int32(n), true
}

// clean is s as the catalog can keep it: UTF-8 without a NUL.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// name is a value of one line: its runs of white space one blank each.
func name(s string) string { return strings.Join(strings.Fields(clean(s)), " ") }

// firstName is the first of values that is a name of 1 to most characters.
func firstName(values []string, most int) string {
	for _, v := range values {
		if n := name(v); n != "" && utf8.RuneCountInString(n) <= most {
			return n
		}
	}
	return ""
}

func attr(t xml.StartElement, key string) string {
	for _, a := range t.Attr {
		if a.Name.Local == key && a.Name.Space == "" {
			return a.Value
		}
	}
	return ""
}

func clip(s string, most int) string {
	if len(s) > most {
		return strings.ToValidUTF8(s[:most], "")
	}
	return s
}
