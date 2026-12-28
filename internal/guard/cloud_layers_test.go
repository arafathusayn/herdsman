package guard

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The rights and the kinds of things know no adapter, and nothing around them.
func TestCloudRightsImportNoneOfTheirAdapters(t *testing.T) {
	importsOnly(t, "cloud/ontology")
	importsOnly(t, "cloud/access", "internal/cloud/ontology")
	for _, core := range []string{"cloud/ontology", "cloud/access"} {
		for _, problem := range cloudImportProblems(t, filepath.Join(repoRoot, "internal", core), []string{"os", "net", "net/http", "database/sql", "time"}) {
			t.Error(problem)
		}
	}
}

// Sealed data is opened with a decision. These packages are the ways around that.
func TestTheCloudHasNoWayAroundItsGuard(t *testing.T) {
	for _, problem := range cloudImportProblems(t, filepath.Join(repoRoot, "internal/cloud"), []string{"unsafe", "reflect"}) {
		t.Error(problem)
	}
	if len(cloudImportProblems(t, filepath.Join(repoRoot, "internal/cloud"), []string{"embed"})) == 0 {
		t.Error("the search finds nothing, not even an import that is there")
	}
}

// mayAskForRights are the packages that may load the rights, and so ask the evaluator.
// Everything else gets a guard or a permit from them.
var mayAskForRights = []string{"internal/cloud/guard"}

// policyLoads finds the uses of access.Builtin in a file, under whatever name it imports
// the package. There is no other way to get the rights.
func policyLoads(t *testing.T, path string, src any) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	name := ""
	for _, imported := range file.Imports {
		if imported.Path.Value == `"`+rootModule+`/internal/cloud/access"` {
			name = "access"
			if imported.Name != nil {
				name = imported.Name.Name
			}
		}
	}
	if name == "." {
		return []string{path + " imports the rights without a name"}
	}
	var found []string
	ast.Inspect(file, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok && s.Sel.Name == "Builtin" {
			if x, ok := s.X.(*ast.Ident); ok && name != "" && x.Name == name {
				found = append(found, fset.Position(s.Pos()).String()+" uses access."+s.Sel.Name)
			}
		}
		return true
	})
	return found
}

func TestOnlyTheGuardAsksForRights(t *testing.T) {
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, dir), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, err := filepath.Rel(repoRoot, filepath.Dir(path))
			if err != nil || slices.Contains(mayAskForRights, filepath.ToSlash(rel)) {
				return err
			}
			for _, problem := range policyLoads(t, path, nil) {
				t.Error(problem)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	const head = "package x\nimport %s\"" + rootModule + "/internal/cloud/access\"\nvar p, _ = %s.%s"
	for _, c := range []struct {
		alias, name, use string
		want             int
	}{{"", "access", "Builtin()", 1}, {"a ", "a", "Builtin()", 1}, {". ", "x", "y", 1}, {"", "access", "Known(1)", 0}, {"a ", "access", "Builtin()", 0}} {
		if got := policyLoads(t, "x.go", fmt.Sprintf(head, c.alias, c.name, c.use)); len(got) != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

func cloudImportProblems(t *testing.T, dir string, forbidden []string) []string {
	t.Helper()
	var problems []string
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imported := range file.Imports {
			for _, name := range forbidden {
				if imported.Path.Value == `"`+name+`"` {
					problems = append(problems, path+" imports "+name)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return problems
}
