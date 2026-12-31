package filenames

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// aPlace finds the fields that may say where a file lies, by their name.
var aPlace = regexp.MustCompile(`(?i)(path|dir|root|folder|file(s|names?)?|place|uri|url|unread)$|(?i)^unread`)

// other are the fields of the REST answers' types, and of what lies beside them,
// named like a place that no answer has as a full path. What a type has that is
// none of an answer is said once for it, as "<package>.<type>".
var other = map[string]string{
	"rest.recordSource.libraryPath": "where the file is to lie within the title's folder, no path of one that lies there",

	"rest.extraRequest":   "a request",
	"rest.ingestRequest":  "a request",
	"rest.v2Payload":      "a report",
	"rest.v2Original":     "a report",
	"rest.v2Sidecar":      "a report: within the package",
	"picture.Report":      "a report",
	"chapters.ReadReport": "a report",
	"model.ScanNote":      "a record, said by GraphQL's ScanNote",

	"library.filledLine":      "a line of a list on the disk",
	"library.Unit":            "a line of a plan on the disk",
	"library.UnitSource":      "a line of a plan on the disk",
	"library.UnitVersion":     "a line of a plan on the disk",
	"library.UnitAsset":       "a line of a plan on the disk",
	"library.UnitSubtitle":    "a line of a plan on the disk",
	"library.UnitExtra":       "a line of a plan on the disk",
	"library.namesStep":       "a line of a plan on the disk",
	"library.namesLine":       "a line of a plan on the disk",
	"library.mappedSidecar":   "a record on the disk",
	"library.subtitleRow":     "a line of a plan on the disk",
	"library.packageSubtitle": "within a package",
	"library.CaptionWindow":   "why a window of a read can't be taken",
}

// named are the types of the REST answers, and where on which route each lies: "" for the answer itself.
var named = map[string][]string{
	"rest.subtitleFile":     {"GET /api/analyze/items/{id} subtitleFiles.*"},
	"rest.analyzeItemView":  {"GET /api/analyze/items/{id} ", "GET /api/analyze/items/{id}/siblings items.*"},
	"rest.extraRecord":      {"GET /api/analyze/extras/{id} "},
	"rest.itemLibrary":      {"GET /api/analyze/items/{id} library"},
	"rest.recordStorage":    {"GET /api/analyze/items/{id} library.storage", "GET /api/analyze/extras/{id} library.storage"},
	"rest.recordSource":     {"GET /api/analyze/items/{id} library.source"},
	"rest.recordBuild":      {"GET /api/analyze/items/{id} library.build"},
	"rest.recordVersion":    {"GET /api/analyze/items/{id} library.current"},
	"rest.extraLibrary":     {"GET /api/analyze/extras/{id} library"},
	"rest.chapterReadJSON":  {"GET /api/chapters/items/{itemId} read", "PUT /api/chapters/items/{itemId} read"},
	"rest.pictureAreaJSON":  {"GET /api/picture/items/{id} ", "PUT /api/picture/items/{id} ", "GET /api/picture/extras/{id} ", "PUT /api/picture/extras/{id} "},
	"picture.Job":           {"POST /api/picture/claim items.*"},
	"chapters.Job":          {"POST /api/chapters/claim items.*"},
	"captions.Job":          {"POST /api/captions/claim items.*"},
	"library.SubtitlesSkip": {"POST /api/library/migrations/{run}/subtitles skipped.*"},
}

// The types REST answers with, and those beside them, are walked in the source: a
// field named like a place is on the lists of its routes, or excepted above.
func TestL_C38_EveryAnswersPlaceIsOnAList(t *testing.T) {
	seen := map[string]bool{}
	for _, pkg := range []string{"rest", "picture", "chapters", "captions", "library", "model"} {
		structs(t, "../"+pkg, func(typ string, field string) {
			typ = pkg + "." + typ
			if !aPlace.MatchString(field) {
				return
			}
			if other[typ] != "" {
				seen[typ] = true
				return
			}
			if other[typ+"."+field] != "" {
				seen[typ+"."+field] = true
				return
			}
			at := named[typ]
			if at == nil {
				t.Errorf("%s has the field %s: on which route does it say where a file lies?", typ, field)
			}
			seen[typ] = true
			for _, place := range at {
				i := strings.LastIndex(place, " ")
				key := strings.TrimPrefix(place[i+1:]+"."+field, ".")
				f := routes[place[:i]]
				if !slices.Contains(f.paths, key) && !slices.Contains(f.texts, key) {
					t.Errorf("%s answers %s (%s.%s), which is on no list", place[:i], key, typ, field)
				}
			}
		})
	}
	for _, list := range []map[string]bool{keys(other), keys(named)} {
		for name := range list {
			if !seen[name] {
				t.Errorf("nothing is left of %s", name)
			}
		}
	}
}

func keys[V any](m map[string]V) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// structs gives each JSON field of the types the package at dir declares; a field
// of an unnamed struct in one is that type's.
func structs(t *testing.T, dir string, each func(typ, field string)) {
	t.Helper()
	pkgs, err := parser.ParseDir(token.NewFileSet(), dir, func(f fs.FileInfo) bool { return !strings.HasSuffix(f.Name(), "_test.go") }, 0)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, pkg := range pkgs {
		for _, file := range pkg.Files {
			for _, decl := range file.Decls {
				types, ok := decl.(*ast.GenDecl)
				if !ok {
					continue
				}
				for _, spec := range types.Specs {
					typ, ok := spec.(*ast.TypeSpec)
					if !ok {
						continue
					}
					ast.Inspect(typ.Type, func(node ast.Node) bool {
						f, ok := node.(*ast.Field)
						if !ok || f.Tag == nil {
							return true
						}
						tag, err := strconv.Unquote(f.Tag.Value)
						if err != nil {
							t.Fatal(err)
						}
						name, _, _ := strings.Cut(reflect.StructTag(tag).Get("json"), ",")
						if name != "" && name != "-" {
							n++
							each(typ.Name.Name, name)
						}
						return true
					})
				}
			}
		}
	}
	if n == 0 {
		t.Fatalf("no JSON field in %s", dir)
	}
}

// graphOther are the GraphQL fields named like a place that say no full path.
var graphOther = map[string]string{
	"FileTrack.file":            "the file's kind, a word",
	"LibrarySource.filename":    "a file's own name",
	"LibrarySource.libraryPath": "where the file is to lie within the title's folder",
	"LibraryFolder.path":        "the path on its volume, which volume says",
	"FolderChoice.path":         "the path on its volume, which volume says",
	"ScanFile.path":             "the path within its folder",
	"ScanFile.folder":           "a library's folder as media:/…, for everybody",
	"ScanFile.file":             "a file's own name",
	"StorageMove.file":          "the path in the title's folder, or a file's own name",
	"StoragePlace.folderName":   "a name already, for everybody",
	"Query.defaultFolder":       "as media:/…, for everybody",
	"Person.birthPlace":         "where a person was born",
	"Item.posterUrl":            "an address of the API",
	"Item.backdropUrl":          "an address of the API",
	"ItemArtwork.url":           "an address of the API",
	"ItemTrailerLink.url":       "an address on the web",
	"MatchCandidate.posterUrl":  "an address on the web",
	"Collection.posterUrl":      "an address of the API",
	"Collection.backdropUrl":    "an address of the API",
	"ExportLink.url":            "an address of the API",
}

// Every text of the GraphQL schema named like a place is on a list or excepted
// above, and each on the lists is a field of the schema that the resolvers name.
func TestL_C38_EveryGraphQLPlaceIsOnAList(t *testing.T) {
	raw, err := os.ReadFile("../graph/schema.graphql")
	if err != nil {
		t.Fatal(err)
	}
	var (
		opens  = regexp.MustCompile(`^(?:extend )?type (\w+)`)
		aField = regexp.MustCompile(`^  (\w+)(?:\(.*\))?: (\[?String!?\]?!?)`)
		typ    string
		fields = map[string]bool{}
	)
	for _, line := range strings.Split(string(raw), "\n") {
		if m := opens.FindStringSubmatch(line); m != nil {
			typ = m[1]
		} else if strings.HasPrefix(line, "}") {
			typ = ""
		}
		m := aField.FindStringSubmatch(line)
		if typ == "" || m == nil {
			continue
		}
		field := typ + "." + m[1]
		fields[field] = true
		_, path := graphPaths[field]
		if aPlace.MatchString(m[1]) && !path && !graphTexts[field] && graphOther[field] == "" {
			t.Errorf("the GraphQL field %s may say where a file lies, and is on no list", field)
		}
	}
	var source strings.Builder
	files, err := filepath.Glob("../graph/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(text)
	}
	for field := range graphOther {
		if !fields[field] {
			t.Errorf("%s is no text of the schema", field)
		}
	}
	for _, list := range []map[string]bool{keys(graphPaths), keys(graphTexts)} {
		for field := range list {
			if !fields[field] {
				t.Errorf("%s is no text of the schema", field)
			}
			if !strings.Contains(source.String(), `"`+field+`"`) {
				t.Errorf("the resolver of %s does not name it", field)
			}
		}
	}
}
