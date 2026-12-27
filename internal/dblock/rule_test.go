package dblock_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// keeps are the functions of the service that may take a connection of the
// pool to keep, each with why it asks the pool nothing while it holds it.
var keeps = map[string]string{
	"internal/compliance/compliance.go Evaluating": "asks all it asks through that connection",
	"internal/itemactions/removal.go removalOn":    "the removal works through it, and lets it go before what asks the pool",
	"internal/itemactions/replace.go lockPath":     "the replace's transaction runs on it",
}

// katalog-manager#132: a job that keeps a connection of the pool, for a lock,
// and asks the pool meanwhile waits for good once every connection is kept so.
// A lock held over work that asks the pool has its connection from this
// package (Open); this test is where a new holder of a pool's connection says
// why it is none such.
func TestNothingElseKeepsAConnectionOfThePool(t *testing.T) {
	root := filepath.Join("..", "..")
	found := map[string]bool{}
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// the tests' helper packages are named …test
			if name := d.Name(); path != root && (strings.HasPrefix(name, ".") || strings.HasSuffix(name, "test") || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		files++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if ok && slices.Contains([]string{"Acquire", "AcquireFunc", "AcquireAllIdle"}, sel.Sel.Name) {
					found[filepath.ToSlash(rel)+" "+fn.Name.Name] = true
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if files < 100 {
		t.Fatalf("%d files of the service read: not all of it", files)
	}
	for place := range found {
		if keeps[place] == "" {
			t.Errorf("%s takes a connection of the pool to keep: a lock held over work that asks the pool takes "+
				"dblock.Open's (katalog-manager#132); if it asks the pool nothing while it holds it, say so in keeps", place)
		}
	}
	for place := range keeps {
		if !found[place] {
			t.Errorf("%s takes no connection of the pool any more: take it out of keeps", place)
		}
	}
}
