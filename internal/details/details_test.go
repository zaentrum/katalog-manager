package details

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Change L.C9 of the specification: what a details file gives. Every title
// here is made up.

func ptr[T any](v T) *T { return &v }

func movie(body string) []byte { return []byte("<movie>" + body + "</movie>") }

func TestLC9TheFieldsAFileGives(t *testing.T) {
	got, err := Parse([]byte("\xEF\xBB\xBF" + `<?xml version="1.0" encoding="UTF-8"?>
	<!-- made by hand -->
	<movie>
		<title>
			The   Harbour
		</title>
		<originaltitle>Le Port</originaltitle>
		<year>1999</year>
		<premiered>2004-05-06</premiered>
		<plot>First line.&#13;
Second &amp; last.</plot>
		<outline>Not this.</outline>
		<genre>Drama</genre><genre> Drama </genre><genre>Road  Movie</genre><genre></genre>
		<rating>7.44</rating>
		<uniqueid type="TMDB">42</uniqueid><uniqueid type="imdb">tt0000042</uniqueid><uniqueid type="anidb">9</uniqueid>
		<tvdbid>77</tvdbid>
		<set><title>A Collection</title><plot>Not the movie's.</plot></set>
		<fileinfo><streamdetails><video><year>1800</year></video></streamdetails></fileinfo>
	</movie>
	https://example.invalid/not/read <<< &nothing;`))
	if err != nil {
		t.Fatal(err)
	}
	want := File{Root: RootMovie, Gave: Gave{Title: "The Harbour", OriginalTitle: "Le Port", Year: ptr(int32(1999)),
		Description: "First line.\nSecond & last.", Genres: []string{"Drama", "Road Movie"}, Rating: ptr(7.4),
		IDs: map[string]string{"tmdb": "42", "imdb": "tt0000042", "tvdb": "77"}}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestLC9TheRulesOfEachField(t *testing.T) {
	long := strings.Repeat("é", 255)
	many := ""
	for i := range 30 {
		many += fmt.Sprintf("<genre>G%02d</genre>", i)
	}
	for _, c := range []struct {
		name, body string
		check      func(Gave) any
		want       any
	}{
		{"a title of 255", "<title>" + long + "</title>", func(g Gave) any { return g.Title }, long},
		{"a title of 256", "<title>" + long + "x</title>", func(g Gave) any { return g.Title }, ""},
		{"the first title that keeps the rule", "<title> </title><title>Two</title><title>Three</title>",
			func(g Gave) any { return g.Title }, "Two"},
		{"a genre of 80", "<genre>" + long[:160] + "</genre>", func(g Gave) any { return len(g.Genres) }, 1},
		{"a genre of 81", "<genre>" + long[:160] + "x</genre>", func(g Gave) any { return len(g.Genres) }, 0},
		{"20 genres at most", many, func(g Gave) any { return len(g.Genres) }, 20},
		{"year 1888", "<year>1888</year>", func(g Gave) any { return *g.Year }, int32(1888)},
		{"year 2100", "<year>2100</year>", func(g Gave) any { return *g.Year }, int32(2100)},
		{"year 1887", "<year>1887</year>", func(g Gave) any { return g.Year }, (*int32)(nil)},
		{"year 2101", "<year>2101</year>", func(g Gave) any { return g.Year }, (*int32)(nil)},
		{"year 0", "<year>0</year>", func(g Gave) any { return g.Year }, (*int32)(nil)},
		{"year of premiered", "<premiered>2004-05-06</premiered>", func(g Gave) any { return *g.Year }, int32(2004)},
		{"a bad year, premiered", "<year>soon</year><premiered>2004</premiered>", func(g Gave) any { return *g.Year }, int32(2004)},
		{"a movie's aired says no year", "<aired>2004-05-06</aired>", func(g Gave) any { return g.Year }, (*int32)(nil)},
		{"rating 0 is none", "<rating>0</rating>", func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"a rating that rounds to 0 is none", "<rating>0.04</rating>", func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"rating 0, then ratings", "<rating>0.0</rating><ratings><rating><value>7</value></rating></ratings>",
			func(g Gave) any { return *g.Rating }, 7.0},
		{"a default rating of 0", "<ratings><rating><value>0</value></rating></ratings>",
			func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"rating 0.1", "<rating>0.1</rating>", func(g Gave) any { return *g.Rating }, 0.1},
		{"a long plot is cut", "<plot>" + strings.Repeat("é", maxDescription+1) + "</plot>",
			func(g Gave) any { return g.Description }, strings.Repeat("é", maxDescription)},
		{"a plot of the most", "<plot>" + strings.Repeat("é", maxDescription) + "</plot>",
			func(g Gave) any { return len([]rune(g.Description)) }, maxDescription},
		{"rating 10", "<rating>10.0</rating>", func(g Gave) any { return *g.Rating }, 10.0},
		{"rating 10.1", "<rating>10.1</rating>", func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"rating -1", "<rating>-1</rating>", func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"rating NaN", "<rating>NaN</rating>", func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"rating 1e1", "<rating>1e1</rating>", func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"the default rating", `<ratings><rating name="a" max="10"><value>3</value></rating>
			<rating name="b" max="100" default="true"><value>66</value></rating></ratings>`,
			func(g Gave) any { return *g.Rating }, 6.6},
		{"the first rating", `<ratings><rating max="5"><value>4</value></rating><rating><value>1</value></rating></ratings>`,
			func(g Gave) any { return *g.Rating }, 8.0},
		{"rating before ratings", `<rating>2</rating><ratings><rating><value>9</value></rating></ratings>`,
			func(g Gave) any { return *g.Rating }, 2.0},
		{"a rating over its own scale", `<ratings><rating max="5"><value>6</value></rating></ratings>`,
			func(g Gave) any { return g.Rating }, (*float64)(nil)},
		{"a scale of 0", `<ratings><rating max="0"><value>6</value></rating></ratings>`,
			func(g Gave) any { return *g.Rating }, 6.0},
		{"an empty plot", "<plot>  </plot>", func(g Gave) any { return g.Description }, ""},
		{"a CDATA plot", "<plot><![CDATA[<b>a</b> & b]]></plot>", func(g Gave) any { return g.Description }, "<b>a</b> & b"},
		{"a plot's own elements are not its text", "<plot>a<b>inside</b>c</plot>", func(g Gave) any { return g.Description }, "ac"},
		{"an IMDb id in <id>", "<id>tt0000007</id>", func(g Gave) any { return g.IDs["imdb"] }, "tt0000007"},
		{"a number in <id>", "<id>7</id>", func(g Gave) any { return len(g.IDs) }, 0},
		{"the older ids", "<tmdbid>1</tmdbid><imdbid>tt2</imdbid><tvdbid>3</tvdbid>",
			func(g Gave) any { return g.IDs }, map[string]string{"tmdb": "1", "imdb": "tt2", "tvdb": "3"}},
		{"uniqueid before the older", `<tmdbid>1</tmdbid><uniqueid type="tmdb">2</uniqueid>`,
			func(g Gave) any { return g.IDs["tmdb"] }, "2"},
		{"no id that is none", `<uniqueid type="tmdb">x</uniqueid><uniqueid type="imdb">42</uniqueid>`,
			func(g Gave) any { return len(g.IDs) }, 0},
	} {
		f, err := Parse(movie(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := c.check(f.Gave); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	// An episode's year is of when it aired.
	f, err := Parse([]byte("<episodedetails><aired>2011-01-02</aired><premiered>1999</premiered></episodedetails>"))
	if err != nil || f.Gave.Year == nil || *f.Gave.Year != 2011 {
		t.Errorf("an episode's year: %v %v", f.Gave.Year, err)
	}
}

func TestLC9TheRootOfATitlesFile(t *testing.T) {
	for typ, root := range map[string]string{"movie": RootMovie, "series": RootShow, "episode": RootEpisode,
		"season": "", "album": "", "track": ""} {
		if got := RootOf(typ); got != root {
			t.Errorf("%s: %q, want %q", typ, got, root)
		}
		if root != "" {
			if f, err := Parse([]byte("<" + root + "/>")); err != nil || f.Root != root {
				t.Errorf("%s: %v %v", root, f.Root, err)
			}
		}
	}
}

func TestLC9OtherEncodings(t *testing.T) {
	latin := `<?xml version="1.0" encoding="ISO-8859-1"?><movie><title>Caf` + "\xe9" + `</title></movie>`
	cp := `<?xml version="1.0" encoding="windows-1252"?><movie><title>Caf` + "\xe9" + ` ` + "\x93" + `A` + "\x94" + `</title></movie>`
	be := []byte{0xFE, 0xFF}
	for _, r := range `<?xml version="1.0" encoding="UTF-16"?><movie><title>Bëta</title></movie>` {
		be = append(be, byte(r>>8), byte(r))
	}
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{"latin-1": {[]byte(latin), "Café"}, "cp1252": {[]byte(cp), "Café “A”"}, "UTF-16 BE": {be, "Bëta"},
		"UTF-8 that says UTF-16": {[]byte(`<?xml version="1.0" encoding="utf-16"?><movie><title>Bëta</title></movie>`), "Bëta"},
		"with its mark": {[]byte("\xef\xbb\xbf" + `<?xml version="1.0" encoding="UTF-16"?><movie><title>Bëta</title></movie>`),
			"Bëta"}} {
		f, err := Parse(c.in)
		if err != nil || f.Gave.Title != c.want {
			t.Errorf("%s: %q %v, want %q", name, f.Gave.Title, err, c.want)
		}
	}
}

func TestLC9FilesThatCannotBeRead(t *testing.T) {
	bomb := `<!DOCTYPE movie [<!ENTITY a "aaaaaaaaaaaaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;">
		<!ENTITY c "&b;&b;&b;&b;&b;&b;&b;&b;&b;&b;">]><movie><title>&c;</title></movie>`
	for name, in := range map[string]string{
		"nothing":            "",
		"white space":        "  \n ",
		"text":               "https://example.invalid/1",
		"half":               "<movie><title>A",
		"another root":       "<album><title>A</title></album>",
		"a root in capitals": "<Movie></Movie>",
		"mismatched":         "<movie></tvshow>",
		"an entity bomb":     bomb,
		"an external entity": `<!DOCTYPE movie [<!ENTITY x SYSTEM "file:///etc/hosts">]><movie><title>&x;</title></movie>`,
		"an HTML entity":     "<movie><title>a&nbsp;b</title></movie>",
		"a lone ampersand":   "<movie><title>a & b</title></movie>",
		"a control byte":     "<movie><title>a\x00b</title></movie>",
		"not UTF-8":          "<movie><title>\xff\xfe\xfd</title></movie>",
		"UTF-32":             "\x00\x00\xfe\xff\x00\x00\x00<",
		"an odd UTF-16":      "\xff\xfe<",
		"unknown encoding":   `<?xml version="1.0" encoding="made-up-1"?><movie/>`,
		"too deep":           "<movie>" + strings.Repeat("<a>", 100000),
		"too deep, whole":    "<movie>" + strings.Repeat("<a>", 100) + strings.Repeat("</a>", 100) + "</movie>",
		"too big":            "<movie>" + strings.Repeat(" ", MaxSize) + "</movie>",
	} {
		started := time.Now()
		f, err := Parse([]byte(in))
		if !errors.Is(err, ErrUnreadable) {
			t.Errorf("%s: %+v %v, want unreadable", name, f, err)
		}
		// Plain text is what does not begin with a tag, and nothing else.
		if plain := name == "nothing" || name == "white space" || name == "text"; errors.Is(err, ErrPlainText) != plain &&
			name != "an odd UTF-16" && name != "UTF-32" {
			t.Errorf("%s: plain text %v, want %v (%v)", name, !plain, plain, err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s took %s", name, took)
		}
	}
}

// The largest file the rules allow is read in a moment, whatever it is made of.
func TestLC9TheLargestFileIsReadInAMoment(t *testing.T) {
	fill := func(open, unit, end string) string {
		return open + strings.Repeat(unit, (MaxSize-len(open)-len(end))/len(unit)) + end
	}
	for name, in := range map[string]string{
		"one value in many pieces": fill("<movie><plot>", "a<!---->", "</plot></movie>"),
		"many genres":              fill("<movie>", "<genre>A</genre>", "</movie>"),
		"many ratings":             fill("<movie><ratings>", "<rating><value>1</value></rating>", "</ratings></movie>"),
		"many elements":            fill("<movie>", "<x/>", "</movie>"),
		"many attributes":          fill("<movie><x", ` a="1"`, "/></movie>"),
		"one long title":           fill("<movie><title>", "a", "</title></movie>"),
	} {
		started := time.Now()
		if _, err := Parse([]byte(in)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if took := time.Since(started); took > 5*time.Second {
			t.Errorf("%s took %s", name, took)
		}
	}
}

// Zeros alone and what is no number are no ids, and a number is written without
// leading zeros (change L.C11 of the specification): in a file that is read, and
// in a record that was read before.
func TestLC11AnIDAsItIsWritten(t *testing.T) {
	for _, c := range []struct{ source, in, want string }{
		{"tmdb", "010", "10"}, {"tvdb", " 7 ", "7"}, {"imdb", "tt0000042", "tt0000042"},
		{"tmdb", "0", ""}, {"tmdb", "000", ""}, {"tvdb", "x7", ""}, {"tmdb", "tt42", ""},
		{"imdb", "tt0000000", ""}, {"imdb", "42", ""},
	} {
		got, ok := ID(c.source, c.in)
		if !ok {
			got = ""
		}
		if got != c.want {
			t.Errorf("%s %q is the id %q, want %q", c.source, c.in, got, c.want)
		}
	}
	got := Merge(Gave{IDs: map[string]string{"tmdb": "0", "tvdb": "07"}}, Gave{IDs: map[string]string{"tmdb": "010", "imdb": "tt0"}})
	if want := map[string]string{"tmdb": "10", "tvdb": "7"}; !reflect.DeepEqual(got.IDs, want) {
		t.Errorf("of records read before: %v, want %v", got.IDs, want)
	}
}

func TestLC9MergingTheFilesOfAShow(t *testing.T) {
	a := Gave{Title: "A", Year: ptr(int32(2001)), IDs: map[string]string{"tmdb": "1"}}
	b := Gave{Title: "B", Description: "b", Genres: []string{"G"}, Rating: ptr(5.0), IDs: map[string]string{"tmdb": "2", "imdb": "tt2"}}
	want := Gave{Title: "A", Year: ptr(int32(2001)), Description: "b", Genres: []string{"G"}, Rating: ptr(5.0),
		IDs: map[string]string{"tmdb": "1", "imdb": "tt2"}}
	if got := Merge(a, b); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	fields := map[string]bool{Title: true, Year: true, Description: true, Genres: true, Rating: true}
	if got := want.Fields(); !reflect.DeepEqual(got, fields) {
		t.Errorf("fields %v", got)
	}
	if got := (Gave{IDs: map[string]string{"tmdb": "1"}}).Fields(); len(got) != 0 {
		t.Errorf("ids are no field of the title yet: %v", got)
	}
	if got := (Gave{OriginalTitle: "o"}).Fields(); !reflect.DeepEqual(got, map[string]bool{OriginalTitle: true}) {
		t.Errorf("the fields of an original title: %v", got)
	}
}

// FuzzParse: whatever a file holds, reading it fails or gives values that keep
// to their rules.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"<movie><title>A</title><year>1999</year><genre>B</genre><rating>5</rating><plot>C</plot></movie>",
		`<tvshow><ratings><rating max="100" default="true"><value>50</value></rating></ratings></tvshow>`,
		`<episodedetails><uniqueid type="imdb">tt1</uniqueid><aired>2001-01-01</aired></episodedetails>`,
		"\xff\xfe<\x00m\x00o\x00v\x00i\x00e\x00/\x00>\x00",
		`<?xml version="1.0" encoding="ISO-8859-1"?><movie><title>` + "\xe9" + `</title></movie>`,
		`<!DOCTYPE movie [<!ENTITY a "b">]><movie><title>&a;</title></movie>`,
		"<movie><a><a><a></a></a></a></movie>tail <",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := Parse(data)
		if err != nil {
			if !errors.Is(err, ErrUnreadable) {
				t.Fatalf("an error that is not of the file: %v", err)
			}
			return
		}
		g := file.Gave
		if file.Root != RootMovie && file.Root != RootShow && file.Root != RootEpisode {
			t.Fatalf("root %q", file.Root)
		}
		text := func(s string, most int) {
			if !utf8.ValidString(s) || strings.ContainsRune(s, 0) || most > 0 && utf8.RuneCountInString(s) > most {
				t.Fatalf("a value that breaks its rule: %q", s)
			}
		}
		text(g.Title, 255)
		text(g.OriginalTitle, 255)
		text(g.Description, 0)
		if len(g.Genres) > 20 {
			t.Fatalf("%d genres", len(g.Genres))
		}
		for _, name := range g.Genres {
			if name == "" {
				t.Fatal("a blank genre")
			}
			text(name, 80)
		}
		if g.Year != nil && (*g.Year < 1888 || *g.Year > 2100) {
			t.Fatalf("year %d", *g.Year)
		}
		if g.Rating != nil && (math.IsNaN(*g.Rating) || *g.Rating < 0 || *g.Rating > 10) {
			t.Fatalf("rating %v", *g.Rating)
		}
		for source, id := range g.IDs {
			if source != "tmdb" && source != "imdb" && source != "tvdb" || len(id) == 0 || len(id) > 20 {
				t.Fatalf("id %q %q", source, id)
			}
		}
	})
}
