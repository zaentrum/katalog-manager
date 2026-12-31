package facts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The database writes the fact of a step's end whatever statement ends it
// (migration 088), but for a statement that marks what it writes as no end
// (factquiet). So every statement of the service that writes a step's status,
// or takes its retry away, is listed here, and what it is: a new one is added
// with what it is.
const (
	// told: what it ends is a fact.
	told = "told"
	// waits: it sets steps waiting or running alone, which is no end.
	waits = "waits"
)

// statements is every declaration with such a statement, or with a report it
// says is no end (NoEnd). One that marks what it writes says why that is no
// end.
var statements = map[string]string{
	// a report, a worker's or the service's own: every one is told but those
	// whose caller says NoEnd, listed below
	"internal/processing/steps.go upsertWith":      told,
	"internal/processing/steps.go legacyUpsertSQL": told,

	// what is told
	"internal/retry/retry.go reap":               told,
	"internal/retry/takein.go settleTakeIns":     told,
	"internal/retry/takein.go claimTakeIns":      told, // a refused transcode's retry taken away
	"internal/processing/files.go FailDiscImage": told,
	"internal/processing/steps.go ReportUnrun":   told,

	// what looks like an end and is none
	"internal/rest/analyzer.go skipSteps":     "no end: the passes that do not apply to what a broken run left",
	"internal/rest/analyzer.go failItem":      "no end: the passes a broken run leaves, set skipped",
	"internal/rest/analyzer.go failAnalysis":  "no end: the passes a broken run leaves, set failed",
	"internal/library/covers.go coverSteps":   "no end: a covered episode's steps, which have no file of their own",
	"internal/library/marks.go LookMarksUp":   "no end: marks to look up by a new match, or none that can be; nothing ran",
	"internal/rest/segments.go lookedUpAgain": "no end: what a pass found by the match before, looked up again",
	"internal/library/retire.go hold":         "no end: an original the deletion gate keeps, which is no failure",
	"internal/tmdb/describe.go stepDescribed": "no end: the look-up of a title an admin describes by hand, which does not apply",
	"internal/retry/manual.go RetryStep":      "no end: a claim for a retry; the scan step it sets done has not run",
	"internal/retry/manual.go RetryFailed":    "no end: a claim for a retry",
	"internal/retry/retry.go claimDue":        "no end: a claim for a retry; the scan step it sets done has not run",
	"internal/retry/retry.go putBack":         "no end: of a step that had ended before its claim, told then; the others are told where nothing retries them",

	// what sets steps waiting or running
	"internal/itemactions/analysis.go forgetTheAnalysis": waits,
	"internal/processing/steps.go ResetForItems":         waits,
	"internal/rest/handover.go lookAgain":                waits,
	"internal/rest/roomwaits.go insertWaiting":           waits,
	"internal/rest/roomwaits.go stepWaits":               waits,
	"internal/rest/roomwaits.go waitForStorage":          waits,
	"internal/rest/subtitlewaits.go sayWaiting":          waits,
	"internal/retry/manual.go resetRetire":               waits,
	"internal/retry/reencode.go resetUnless":             waits,
	"internal/retry/replaced.go claimAnalysis":           waits,
	"internal/retry/takein.go takeInDue":                 waits,
	"internal/store/fileids.go lookUpByIDs":              waits,
	"internal/tmdb/service.go RetryNotFound":             waits,
}

// The reader of the statements sees them also where a statement is made by
// Sprintf or by +=, names its table by a constant of another package, or ends a
// step by taking its retry away alone.
func TestTheStatementsAreReadInTheFormsTheyAreWritten(t *testing.T) {
	const tb = "com_nalet_katalog_itemprocessingsteps"
	root := t.TempDir()
	for path, src := range map[string]string{
		"internal/a/a.go": "package a\n\nconst Table = `" + tb + "`\n",
		"internal/b/b.go": `package b

func sprintf()  { q(fmt.Sprintf("UPDATE %s SET status = '%s'", "` + tb + `", "done")) }
func appended() { s := "UPDATE ` + tb + ` SET "; s += "status = 'done'"; q(s) }
func foreign()  { q("UPDATE " + a.Table + " SET status = 'done'") }
func unretried() { q("UPDATE ` + tb + ` SET nextretryat = NULL WHERE status = 'failed'") }
func quiet()    { s := "UPDATE ` + tb + ` SET status = 'done'"; s += ", factquiet = statement_timestamp()"; q(s) }
func other()    { q("UPDATE ` + tb + ` SET details = NULL"); q(fmt.Sprintf("UPDATE %s SET status = 'done'", "another")) }
`,
	} {
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]bool{"internal/b/b.go sprintf": false, "internal/b/b.go appended": false, "internal/b/b.go foreign": false,
		"internal/b/b.go unretried": false, "internal/b/b.go quiet": true}
	if got := writers(t, root); !maps.Equal(got, want) {
		t.Errorf("read: %v\nwant: %v", got, want)
	}
}

// The statements of the service that write a step's status are those listed,
// and the ones that mark what they write as no end are those listed with why.
func TestEveryStatementThatEndsAStepIsKnown(t *testing.T) {
	found := writers(t, "../..")
	var names []string
	for name := range found {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		quiet := found[name]
		listed, ok := statements[name]
		switch {
		case !ok:
			t.Errorf("%s writes a step's status and is not listed: say in statements what it is", name)
		case quiet && !strings.HasPrefix(listed, "no end: "):
			t.Errorf("%s keeps a fact back (factquiet) and is listed as %q: say why what it writes is no end", name, listed)
		case !quiet && listed != told && listed != waits:
			t.Errorf("%s is listed as %q and marks nothing: what it ends is told", name, listed)
		}
	}
	for name := range statements {
		if _, ok := found[name]; !ok {
			t.Errorf("%s is listed and writes no step's status", name)
		}
	}
}

var (
	writes    = regexp.MustCompile(`(?is)\b(INSERT\s+INTO|UPDATE)\s+com_nalet_katalog_itemprocessingsteps\b`)
	insert    = regexp.MustCompile(`(?is)\bINSERT\s+INTO\s+com_nalet_katalog_itemprocessingsteps(\s+AS\s+\w+)?\s*\(([^)]*)\)`)
	setOf     = regexp.MustCompile(`(?s)\bSET\b(.*?)(\bWHERE\b|\bFROM\b|\bRETURNING\b|$)`)
	status    = regexp.MustCompile(`(^|,)\s*status\s*=`)
	unretried = regexp.MustCompile(`(?i)(^|,)\s*nextretryat\s*=\s*NULL\b`)
	verb      = regexp.MustCompile(`%[sdvq]`)
)

// writers answers every declaration under root with a statement that writes a
// step's status or takes its retry away, and whether it marks what it writes
// as no end.
func writers(t *testing.T, root string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for name, d := range declared(t, root) {
		for _, s := range d.texts {
			if !statement.MatchString(s.own) || !writes.MatchString(s.whole) || !writesEnd(s.whole) {
				continue
			}
			out[name] = out[name] || slices.ContainsFunc(d.texts, func(o text) bool { return strings.Contains(o.whole, "factquiet") })
		}
		if d.noEnd {
			out[name] = true
		}
	}
	return out
}

// statement is a word a statement that writes begins with.
var statement = regexp.MustCompile(`(?i)\b(INSERT\s+INTO|UPDATE)\b`)

// text is a string a declaration writes: its own literals, and with what it
// joins of others put in (flatten).
type text struct{ own, whole string }

// declaration is the strings a function, a constant or a variable writes, and
// whether it makes a report that is no end.
type declaration struct {
	texts []text
	noEnd bool
}

// declared answers every declaration of the service under root, by its file
// and name.
func declared(t *testing.T, root string) map[string]declaration {
	t.Helper()
	fset := token.NewFileSet()
	type decl struct {
		name string
		node ast.Node
	}
	packages := map[string][]decl{}
	// the constants and variables of each package, by the name another names
	// them by
	exported := map[string]ast.Node{}
	err := filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			// test helpers are no part of the service
			if n := e.Name(); n == "storetest" || n == "factstest" || n == "testdata" || (path != root && strings.HasPrefix(n, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				packages[dir] = append(packages[dir], decl{filepath.ToSlash(rel) + " " + d.Name.Name, d})
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						packages[dir] = append(packages[dir], decl{filepath.ToSlash(rel) + " " + v.Names[0].Name, v})
						exported[file.Name.Name+"."+v.Names[0].Name] = v
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]declaration{}
	for _, decls := range packages {
		named := maps.Clone(exported)
		for _, d := range decls {
			named[d.name[strings.LastIndex(d.name, " ")+1:]] = d.node
		}
		for _, d := range decls {
			// two methods of one name in a file are read as one
			of := out[d.name]
			of.noEnd = of.noEnd || saysNoEnd(d.node)
			for _, e := range append(expressions(d.node), appended(d.node)...) {
				own, whole := flatten(e, named, 0)
				of.texts = append(of.texts, text{own, whole})
			}
			out[d.name] = of
		}
	}
	return out
}

// saysNoEnd says whether a declaration makes a report that is no end.
func saysNoEnd(n ast.Node) (found bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "NoEnd" {
				found = true
			}
		}
		return !found
	})
	return found
}

// writesEnd says whether a statement writes a status, or takes a retry away.
func writesEnd(sql string) bool {
	if m := insert.FindStringSubmatch(sql); m != nil {
		return slices.ContainsFunc(strings.Split(m[2], ","), func(c string) bool { return strings.TrimSpace(c) == "status" })
	}
	for _, m := range setOf.FindAllStringSubmatch(sql, -1) {
		// a SET clause, or one built elsewhere, which may set anything
		if status.MatchString(m[1]) || unretried.MatchString(m[1]) || strings.Contains(m[1], "‹") {
			return true
		}
	}
	return false
}

// appended are the strings a declaration puts together by +=: of each variable
// it appends to, everything it assigns to it, in the order it is written.
func appended(n ast.Node) []ast.Expr {
	grown := map[string]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok && a.Tok == token.ADD_ASSIGN {
			if id, ok := a.Lhs[0].(*ast.Ident); ok {
				grown[id.Name] = true
			}
		}
		return true
	})
	whole := map[string]ast.Expr{}
	ast.Inspect(n, func(n ast.Node) bool {
		a, ok := n.(*ast.AssignStmt)
		if !ok || len(a.Lhs) != len(a.Rhs) {
			return true
		}
		for i, l := range a.Lhs {
			id, ok := l.(*ast.Ident)
			if !ok || !grown[id.Name] {
				continue
			}
			if before := whole[id.Name]; before != nil {
				whole[id.Name] = &ast.BinaryExpr{X: before, Op: token.ADD, Y: a.Rhs[i]}
			} else {
				whole[id.Name] = a.Rhs[i]
			}
		}
		return true
	})
	return slices.Collect(maps.Values(whole))
}

// sprintf is the call e makes of fmt.Sprintf, nil when it is none.
func sprintf(e ast.Node) *ast.CallExpr {
	c, ok := e.(*ast.CallExpr)
	if !ok || len(c.Args) == 0 {
		return nil
	}
	if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "Sprintf" {
		return c
	}
	return nil
}

// expressions are the string expressions of a declaration: each literal, each
// chain of them joined by +, and each Sprintf, once.
func expressions(n ast.Node) []ast.Expr {
	var out []ast.Expr
	ast.Inspect(n, func(n ast.Node) bool {
		switch e := n.(type) {
		case *ast.BinaryExpr:
			if e.Op == token.ADD {
				out = append(out, e)
				return false
			}
		case *ast.BasicLit:
			if e.Kind == token.STRING {
				out = append(out, e)
			}
		case *ast.CallExpr:
			if sprintf(e) != nil {
				out = append(out, e)
				return false
			}
		}
		return true
	})
	return out
}

// flatten answers an expression's own literals, and its text with what it
// joins of the package's declarations put in; what is built elsewhere stands as
// ‹name›.
func flatten(e ast.Expr, named map[string]ast.Node, depth int) (own, whole string) {
	switch e := e.(type) {
	case *ast.BasicLit:
		s, err := strconv.Unquote(e.Value)
		if err != nil {
			s = e.Value
		}
		return s, s
	case *ast.BinaryExpr:
		a, b := flatten(e.X, named, depth)
		c, d := flatten(e.Y, named, depth)
		return a + c, b + d
	case *ast.ParenExpr:
		return flatten(e.X, named, depth)
	}
	if c := sprintf(e); c != nil {
		format, whole := flatten(c.Args[0], named, depth)
		args, i := c.Args[1:], 0
		return format, verb.ReplaceAllStringFunc(whole, func(v string) string {
			if i >= len(args) {
				return v
			}
			_, arg := flatten(args[i], named, depth)
			i++
			return arg
		})
	}
	name := ""
	switch x := e.(type) {
	case *ast.Ident:
		name = x.Name
	case *ast.SelectorExpr:
		if pkg, ok := x.X.(*ast.Ident); ok {
			name = pkg.Name + "." + x.Sel.Name
		}
	case *ast.CallExpr:
		if id, ok := x.Fun.(*ast.Ident); ok {
			name = id.Name
		}
	}
	if n, ok := named[name]; ok && depth < 3 {
		var all strings.Builder
		for _, inner := range expressions(n) {
			_, w := flatten(inner, named, depth+1)
			all.WriteString(w)
			all.WriteString(" ")
		}
		if all.Len() > 0 {
			return "", all.String()
		}
	}
	return "", "‹" + name + "›"
}
