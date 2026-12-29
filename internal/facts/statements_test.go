package facts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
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
// (factquiet). So every statement of the service that writes a step's status is
// listed here, and what it is: a new one is added with what it is.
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
	"internal/retry/retry.go reap":           told,
	"internal/retry/takein.go settleTakeIns": told,

	// what looks like an end and is none
	"internal/rest/analyzer.go skipSteps":    "no end: the passes that do not apply to what a broken run left",
	"internal/rest/analyzer.go failItem":     "no end: the passes a broken run leaves, set skipped",
	"internal/rest/analyzer.go failAnalysis": "no end: the passes a broken run leaves, set failed",
	"internal/library/covers.go coverSteps":  "no end: a covered episode's steps, which have no file of their own",
	"internal/library/retire.go hold":        "no end: an original the deletion gate keeps, which is no failure",
	"internal/retry/manual.go RetryStep":     "no end: a claim for a retry; the scan step it sets done has not run",
	"internal/retry/manual.go RetryFailed":   "no end: a claim for a retry",
	"internal/retry/retry.go claimDue":       "no end: a claim for a retry; the scan step it sets done has not run",
	"internal/retry/retry.go putBack":        "no end: a step put back stands as before its claim, and was told then",

	// what sets steps waiting or running
	"internal/itemactions/analysis.go forgetTheAnalysis": waits,
	"internal/processing/steps.go ReportUnrun":           waits,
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
	writes = regexp.MustCompile(`(?is)\b(INSERT\s+INTO|UPDATE)\s+com_nalet_katalog_itemprocessingsteps\b`)
	insert = regexp.MustCompile(`(?is)\bINSERT\s+INTO\s+com_nalet_katalog_itemprocessingsteps(\s+AS\s+\w+)?\s*\(([^)]*)\)`)
	setOf  = regexp.MustCompile(`(?s)\bSET\b(.*?)(\bWHERE\b|\bFROM\b|\bRETURNING\b|$)`)
	status = regexp.MustCompile(`(^|,)\s*status\s*=`)
)

// writers answers every declaration under root with a statement that writes a
// step's status, and whether it marks what it writes as no end.
func writers(t *testing.T, root string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	type decl struct {
		name string
		node ast.Node
	}
	packages := map[string][]decl{}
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
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]bool{}
	for _, decls := range packages {
		named := map[string]ast.Node{}
		for _, d := range decls {
			named[d.name[strings.LastIndex(d.name, " ")+1:]] = d.node
		}
		for _, d := range decls {
			for _, e := range expressions(d.node) {
				own, whole := flatten(e, named, 0)
				if !regexp.MustCompile(`(?i)\b(INSERT\s+INTO|UPDATE)\b`).MatchString(own) || !writes.MatchString(whole) || !writesStatus(whole) {
					continue
				}
				quiet := false
				for _, other := range expressions(d.node) {
					_, all := flatten(other, named, 0)
					quiet = quiet || strings.Contains(all, "factquiet")
				}
				out[d.name] = out[d.name] || quiet
			}
			if saysNoEnd(d.node) {
				out[d.name] = true
			}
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

func writesStatus(sql string) bool {
	if m := insert.FindStringSubmatch(sql); m != nil {
		return slices.ContainsFunc(strings.Split(m[2], ","), func(c string) bool { return strings.TrimSpace(c) == "status" })
	}
	for _, m := range setOf.FindAllStringSubmatch(sql, -1) {
		// a SET clause, or one built elsewhere, which may set anything
		if status.MatchString(m[1]) || strings.Contains(m[1], "‹") {
			return true
		}
	}
	return false
}

// expressions are the string expressions of a declaration: each literal, and
// each chain of them joined by +, once.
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
	name := ""
	switch x := e.(type) {
	case *ast.Ident:
		name = x.Name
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
