package library

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// unknownCodes are the names of names keptCodes has no code of.
func unknownCodes(names []string) (out []string) {
	for _, n := range names {
		if _, ok := keptCodes[n]; !ok {
			out = append(out, n)
		}
	}
	return out
}

// keptNamesOf are the names the source src keeps an original for: what it adds to
// an answer (held.add("x", …)), or writes into one (held["x"] = …), as far as
// it writes the name out: of one put together with a stream, the part before
// the colon.
func keptNamesOf(t *testing.T, src any) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "contract.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	var literal func(e ast.Expr) string
	literal = func(e ast.Expr) string {
		switch e := e.(type) {
		case *ast.BasicLit:
			s, _ := strconv.Unquote(e.Value)
			name, _, _ := strings.Cut(s, ":")
			return name
		case *ast.BinaryExpr:
			return literal(e.X)
		case *ast.CallExpr:
			if s, ok := e.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Sprintf" {
				return literal(e.Args[0])
			}
		}
		return ""
	}
	found := map[string]bool{}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if s, ok := n.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "add" && len(n.Args) == 2 {
				found[literal(n.Args[0])] = true
			}
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				if at, ok := l.(*ast.IndexExpr); ok {
					if id, ok := at.X.(*ast.Ident); ok && (id.Name == "held" || id.Name == "out") {
						found[literal(at.Index)] = true
					}
				}
			}
		}
		return true
	})
	delete(found, "")
	return slices.Sorted(maps.Keys(found))
}

// sources are the files of the package but its tests that begin with prefix.
func sources(t *testing.T, prefix string) []string {
	t.Helper()
	all, err := filepath.Glob(prefix + "*.go")
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(all, func(p string) bool { return strings.HasSuffix(p, "_test.go") })
}

// Every name the gate or the contract's check can keep an original for is a
// code of keptCodes: a name one of them learns is added there, or fails here.
func TestEveryNameAnOriginalIsKeptForIsACode(t *testing.T) {
	for what, names := range map[string][]string{
		"what a package has less of":   slices.Collect(maps.Keys(lossWords)),
		"a stream":                     slices.Collect(maps.Keys(streamWords)),
		"a list of languages":          slices.Collect(maps.Keys(languageWords)),
		"the gate's own flags":         GateFlags,
		"what nobody's word lets go":   contractNever,
		"the keys of the check's test": contractKeys,
	} {
		if len(names) == 0 {
			t.Errorf("%s: no names", what)
		}
		if none := unknownCodes(names); len(none) > 0 {
			t.Errorf("%s: %q have no code: add them to keptCodes", what, none)
		}
	}
	var keys []string
	for _, path := range sources(t, "contract") {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		of := keptNamesOf(t, b)
		keys = append(keys, of...)
		if none := unknownCodes(of); len(none) > 0 {
			t.Errorf("%s keeps an original for %q, which have no code: add them to keptCodes", path, none)
		}
	}
	if len(keys) < 15 {
		t.Errorf("read %q alone of the check's sources", keys)
	}
	// a new key is seen in each form one is written in
	got := keptNamesOf(t, `package x
func f() { held.add("one", why); held["two"] = why; held.add("three:"+i, why); held[fmt.Sprintf("four:%d", i)] = why; held.add(k, why) }`)
	if !slices.Equal(got, []string{"four", "one", "three", "two"}) || len(unknownCodes(got)) != 4 {
		t.Errorf("the names read of a source: %q", got)
	}
	// and one that names a stream may
	for _, n := range slices.Concat(slices.Collect(maps.Keys(streamWords)), slices.Collect(maps.Keys(languageWords))) {
		if !keptCodes[n] {
			t.Errorf("%s names a stream or a language, which its code may not", n)
		}
	}
}

// Every answer the gate builds that keeps an original as not known says by what
// code.
func TestEveryAnswerThatIsNotKnownHasItsCode(t *testing.T) {
	n := 0
	for _, path := range sources(t, "") {
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			lit, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "Gate" {
				return true
			}
			has := map[string]bool{}
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					has[kv.Key.(*ast.Ident).Name] = true
				}
			}
			if has["Unknown"] {
				if n++; !has["unknownCode"] {
					t.Errorf("%s: a gate that says Unknown and no unknownCode", set.Position(lit.Pos()))
				}
			}
			return true
		})
	}
	if n < 5 {
		t.Errorf("%d answers read", n)
	}
}

// A code is a name of the gate, with the stream or the language it is of: any
// other text a name holds, which a record may have given it, is cut, and what
// is no name then is records.
func TestACodeIsNoTextOfARecord(t *testing.T) {
	for name, want := range map[string]string{
		"hdr":                                "hdr",
		"subtitleLanguages:de":               "subtitleLanguages:de",
		"subtitleLanguages:zh-Hant":          "subtitleLanguages:zh-Hant",
		"audioLanguages:pt-BR":               "audioLanguages:pt-BR",
		"audioLanguages:es-419":              "audioLanguages:es-419",
		"subtitleLanguages:zh-Hans-CN":       "subtitleLanguages:zh-Hans-CN",
		"subtitleTrack:" + rtSource + ":deu": "subtitleTrack:" + rtSource + ":deu",
		// a name, put together as a language's tag is
		"audioLanguages:la-casa-de-papel":    "audioLanguages",
		"subtitleLanguages:en-forced":        "subtitleLanguages",
		"subtitleLanguages:de-DEU":           "subtitleLanguages",
		"subtitleLanguages:de-CH-1901":       "subtitleLanguages",
		"subtitleLanguages:de-CH-Latn":       "subtitleLanguages",
		"subtitleLanguages:the commentary":   "subtitleLanguages",
		"subtitleTrack:4":                    "subtitleTrack:4",
		"subtitleTrack:" + rtSource + ":4":   "subtitleTrack:" + rtSource + ":4",
		"attachment:cover of the film.jpg":   "attachment",
		"dataStream:/media/films/a film.mkv": "dataStream",
		"hdr:PQ":                             "hdr",
		"/media/films/a film.mkv":            keptRecords,
		"a sentence: of the gate":            keptRecords,
		"":                                   keptRecords,
	} {
		if got := keptCode(name); got != want {
			t.Errorf("the code of %q is %q, want %q", name, got, want)
		}
	}
	if got := keptCodesOf("hdr", "subtitleTrack:4", "hdr", "alpha"); !slices.Equal(got, []string{"alpha", "hdr", "subtitleTrack:4"}) {
		t.Errorf("the codes %q", got)
	}
	if got := (Gate{Unknown: "a new sentence nobody gave a code"}).keepsFor(); !slices.Equal(got, []string{keptRecords}) {
		t.Errorf("kept with no code: %q", got)
	}
}

// Of every title the check's tests make, one the gate keeps has codes, each of
// the list, and one it lets go none.
func TestAKeptTitleHasItsCodes(t *testing.T) {
	seen := map[string]bool{}
	askedOnDisk(t, func(name, _ string, g Gate) {
		if g.pkg == nil && g.unknownCode == "" {
			return // a file that is no JSON is an error, and no answer of the gate
		}
		codes := g.keepsFor()
		if (g.Keeps() != "") != (len(codes) > 0) {
			t.Errorf("%s: kept for %q, codes %q", name, g.Keeps(), codes)
		}
		for _, c := range codes {
			if keptCode(c) != c {
				t.Errorf("%s: %q is no code", name, c)
			}
			of, _, _ := strings.Cut(c, ":")
			seen[of] = true
		}
		// records stands for what has no other code: only where records it is
		if slices.Equal(codes, []string{keptRecords}) && g.contract[keptRecords] == "" && g.unknownCode != keptRecords && !g.probeUnread {
			t.Errorf("%s: kept for %q, and no code says so", name, g.Keeps())
		}
	})
	for _, c := range []string{"duration", "pictures", "soundStart", "interlaced", keptCaptionsUnknown, keptPackage, keptRecords,
		keptSources, "subtitleCues", "chapters", "frameRate", "chroma"} {
		if !seen[c] {
			t.Errorf("no title is kept for %s", c)
		}
	}
}

// The answers the gate gives before it compares anything have their codes.
func TestWhatTheGateCannotReadHasItsCode(t *testing.T) {
	withTheContract(t)
	over := func(rel func(w *wholeTitle) string, content string) func(t *testing.T, w *wholeTitle) {
		return func(t *testing.T, w *wholeTitle) {
			if err := os.WriteFile(filepath.Join(w.ItemDir, rel(w)), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, c := range []struct {
		name  string
		spoil func(t *testing.T, w *wholeTitle)
		want  string
	}{
		{"its package", over(func(w *wholeTitle) string { return "versions/" + w.VersionID + "/" + PackageFile }, `{"a": 1, "a": 2}`), keptPackage},
		{"its record", over(func(w *wholeTitle) string { return "sources/" + w.SourceID + "/source.json" }, `{"a": 1, "a": 2}`), keptRecords},
		{"its probe", over(func(w *wholeTitle) string { return "sources/" + w.SourceID + "/" + ProbeFile }, `[1]`), keptRecords},
		{"which original", func(t *testing.T, w *wholeTitle) { w.SourceID = "" }, keptSources},
		{"it fails", func(t *testing.T, _ *wholeTitle) {
			askContract = func(string, string, []string, GateFacts) map[string]string { panic("a failure") }
		}, keptGateFailed},
	} {
		t.Run(c.name, func(t *testing.T) {
			withTheContract(t)
			w := wholeTitleIn(t, t.TempDir(), nil)
			c.spoil(t, w)
			ids := []string{w.SourceID}
			if w.SourceID == "" {
				ids = nil
			}
			g, err := ReadGateWith(w.ItemDir, w.VersionID, w.facts(t), ids...)
			if err != nil || !slices.Contains(g.keepsFor(), c.want) {
				t.Errorf("kept for %q, codes %q, %v; want %s", g.Keeps(), g.keepsFor(), err, c.want)
			}
		})
	}
	if g, err := ExtraGate(""); err != nil || !slices.Equal(g.keepsFor(), []string{keptNoRecord}) {
		t.Errorf("an extra: %q, %v", g.keepsFor(), err)
	}
}
