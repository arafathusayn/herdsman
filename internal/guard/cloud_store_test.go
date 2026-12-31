package guard

import (
	"errors"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The packages of the Cloud's stored things own their ports. The store meets
// them, and does not know the daemon.
func TestTheCloudsStoreIsAnAdapter(t *testing.T) {
	importsOnly(t, "cloud/id")
	for _, core := range []string{"graph", "audit", "operation", "receipt"} {
		importsOnly(t, "cloud/"+core, "internal/cloud/id")
	}
	domains := []string{"internal/cloud/id", "internal/cloud/graph", "internal/cloud/audit", "internal/cloud/operation", "internal/cloud/receipt"}
	importsOnly(t, "cloud/change", domains...)
	importsOnly(t, "cloud/sqlite", append(domains, "internal/cloud/access", "internal/cloud/change", "internal/cloud/clients", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/figures", "internal/cloud/grants", "internal/cloud/ontology", "internal/cloud/people", "internal/cloud/projects", "internal/cloud/usage", "internal/sqlitefile")...)
}

// Every package whose tests can open the Cloud's store ends them at once when a call to the
// store is inside another one. The go command follows the imports, so a helper of the
// repository that hides the store counts too. Only a test that starts herdsman as a program
// is not seen, and the check could not reach into that.
func TestTestsOfTheCloudsStoreRefuseNestedCalls(t *testing.T) {
	const store = rootModule + "/internal/cloud/sqlite" // Its own tests have it under a second name.
	cmd := exec.Command("go", "list", "-test", "-f", `{{range .Deps}}{{if eq . "`+store+`" "`+store+` [`+store+`.test]"}}{{$.ImportPath}} {{$.Dir}}{{"\n"}}{{end}}{{end}}`, "./...")
	cmd.Dir = repoRoot
	out, err := cmd.Output()
	checked := 0
	for line := range strings.Lines(string(out)) {
		name, dir, _ := strings.Cut(strings.TrimSpace(line), " ")
		if name, isTest := strings.CutSuffix(name, ".test"); isTest {
			checked++
			if !refusesNesting(t, dir) {
				t.Errorf("%s: its tests can open the Cloud's store; add this line to one of its test files: func init() { sqlite.Calls = storetest.NoNesting }", name)
			}
		}
	}
	if err != nil || checked < 2 {
		t.Errorf("only %d packages open the store in tests: %v", checked, err)
	}
}

// refusesNesting looks for the line in what runs before the tests of a folder.
func refusesNesting(t *testing.T, dir string) (found bool) {
	pkg, err := build.ImportDir(dir, 0) // It leaves out files of other systems.
	for _, name := range slices.Concat(pkg.TestGoFiles, pkg.XTestGoFiles) {
		file, failed := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		if err = errors.Join(err, failed); failed != nil {
			break
		}
		for _, d := range file.Decls {
			if f, ok := d.(*ast.FuncDecl); ok && f.Recv == nil && (f.Name.Name == "init" || f.Name.Name == "TestMain") {
				for _, s := range f.Body.List {
					a, ok := s.(*ast.AssignStmt)
					found = found || ok && strings.TrimPrefix(types.ExprString(a.Lhs[0]), "sqlite.") == "Calls" && types.ExprString(a.Rhs[0]) == "storetest.NoNesting"
				}
			}
		}
	}
	if err != nil {
		t.Error(err)
	}
	return found
}
