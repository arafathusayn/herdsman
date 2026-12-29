package guard

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

func TestTheCloudsServerHasItsOwnLayers(t *testing.T) {
	const people = "internal/cloud/people"
	importsOnly(t, "cloud/privatefile")
	importsOnly(t, "cloud/guard", "internal/cloud/access", people)
	importsOnly(t, "cloud/decision", "internal/cloud/access", "internal/cloud/audit", "internal/cloud/id", people)
	importsOnly(t, "cloud/clients", "internal/cloud/access", "internal/cloud/change", "internal/cloud/decision", "internal/cloud/id", "internal/cloud/operation", people, "internal/cloud/receipt")
	importsOnly(t, "cloud/grants", "internal/cloud/access", "internal/cloud/audit", "internal/cloud/decision", people)
	importsOnly(t, "cloud/projects", "internal/cloud/access", "internal/cloud/audit", "internal/cloud/change", "internal/cloud/decision", "internal/cloud/graph", "internal/cloud/id",
		"internal/cloud/ontology", "internal/cloud/operation", people, "internal/cloud/receipt")
	importsOnly(t, "cloud/figures", "internal/cloud/access", "internal/cloud/audit", "internal/cloud/decision", people, "internal/cloud/usage")
	importsOnly(t, "cloud/directory", "internal/cloud/access", "internal/cloud/decision", "internal/cloud/id", people)
	importsOnly(t, "cloud/adapter/kinds", "internal/cloud/graph", "internal/cloud/ontology")
	importsOnly(t, "cloud/surface/rpc", "internal/cloud/clients", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/figures", "internal/cloud/guard", people, "internal/cloud/projects", "internal/cloud/usage", "sdk/cloud", "sdk/cloud/v1beta1", "sdk/rpc")
	importsOnly(t, "cloud/surface/oauth", "internal/cloud/clients", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/guard", people, "internal/cloud/projects")
	importsOnly(t, "cloud/surface/mcp", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/guard", people, "internal/cloud/projects")
	importsOnly(t, "cloud/limit")
	importsOnly(t, "cloud/surface/web", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/figures", "internal/cloud/guard", people, "internal/cloud/projects", "internal/cloud/usage", "sdk/cloud")
	importsOnly(t, "cloud/intake", "internal/cloud/access", "internal/cloud/adapter/otlplogs", "internal/cloud/guard", people, "internal/cloud/usage")
	importsOnly(t, "cloud/server", "internal/cloud/guard", people)
	importsOnly(t, "cloud/sealed")
	importsOnly(t, "cloud/installation", "internal/cloud/origin", "internal/cloud/privatefile", "internal/cloud/receipt", "internal/cloud/sealed", "internal/cloud/sqlite", "internal/sys")
}

// cloudServer are the packages that only a server of the Cloud needs.
var cloudServer = []string{"internal/cloud/guard", "internal/cloud/intake", "internal/cloud/server", "internal/cloud/installation", "internal/cloud/sqlite", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/projects", "internal/cloud/clients", "internal/cloud/grants", "internal/cloud/figures", "internal/cloud/limit", "internal/cloud/surface/rpc", "internal/cloud/surface/oauth", "internal/cloud/surface/mcp", "internal/cloud/surface/web"}

// The Cloud runs only when somebody calls herdsman cloud. The web app and the daemon serve
// nothing of it, and one file joins its parts.
func TestNothingElseServesTheCloud(t *testing.T) {
	closure, err := importClosure(guardConfig{root: repoRoot, env: os.Environ()}, []string{rootModule + "/internal/web", rootModule + "/internal/daemon"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(closure, rootModule+"/internal/web") {
		t.Fatal("the search finds nothing")
	}
	for _, name := range cloudServer {
		if slices.Contains(closure, rootModule+"/"+name) {
			t.Errorf("the web app or the daemon reaches %s", name)
		}
	}
	files, err := filepath.Glob(filepath.Join(repoRoot, "cmd/herdsman/*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var joined []string
	for _, path := range files {
		imports, err := fileImports(".", filepath.ToSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(path, "_test.go") && slices.ContainsFunc(imports, func(i string) bool { return slices.Contains(cloudServer, strings.TrimPrefix(i, rootModule+"/")) }) {
			joined = append(joined, filepath.Base(path))
		}
	}
	if !slices.Equal(joined, []string{"cmd_cloud.go"}) {
		t.Errorf("the Cloud is joined in %v", joined)
	}
}

// The guard holds each answer until the sign-in was looked at once more. So nothing else
// runs the handler of a route.
func TestOnlyTheGuardRunsAHandler(t *testing.T) {
	calls := regexp.MustCompile(`\.Handler\([^)]`)
	found := map[string]int{}
	for _, top := range []string{"internal/cloud", "cmd/herdsman"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, top), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			text, err := os.ReadFile(path)
			if n := len(calls.FindAll(text, -1)); n > 0 {
				found[filepath.ToSlash(path)] = n
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if want := map[string]int{filepath.ToSlash(filepath.Join(repoRoot, "internal/cloud/guard/serve.go")): 1}; !maps.Equal(found, want) {
		t.Errorf("handlers run in %v, want %v", found, want)
	}
}

// A change that takes a right away cancels the open answers that were made with it. The
// store sees to that where a link ends, so no other place may end or change one.
// Whoever adds a kind of link has to say who loses a right when one ends.
func TestTheRecordSaysWhoLosesWithEachLink(t *testing.T) {
	record := readRepoFile(t, "docs/adr/0054-how-a-call-to-the-cloud-gets-its-answer.md")
	rows := map[string]string{}
	for _, row := range regexp.MustCompile("(?m)^\\| `(\\w+)` \\| ([^|]+) \\| [^|]+ \\|$").FindAllStringSubmatch(record, -1) {
		rows[row[1]] = row[2]
	}
	want := map[string]string{}
	for _, kind := range ontology.Builtin().Links() {
		want[string(kind)] = string(access.LostWith(kind))
	}
	if !maps.Equal(rows, want) {
		t.Errorf("the record says %v, and the program %v", rows, want)
	}
}

func TestOneDoorEndsALink(t *testing.T) {
	const door = "internal/cloud/sqlite/tx.go"
	ends := regexp.MustCompile(`(?is)(UPDATE|DELETE\s+FROM|REPLACE\s+INTO)\s+(OR\s+\w+\s+)?["\x60]?link\b`)
	found := map[string]int{}
	err := filepath.WalkDir(filepath.Join(repoRoot, "internal/cloud"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		text, err := os.ReadFile(path)
		if n := len(ends.FindAll(text, -1)); n > 0 {
			found[filepath.ToSlash(path)] = n
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(repoRoot, door)
	if want := map[string]int{filepath.ToSlash(file): 2}; !maps.Equal(found, want) {
		t.Fatalf("links end in %v, want %v", found, want)
	}
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	// Each of the two functions notes the loss before it ends anything.
	for _, part := range ends.Split(string(text), -1)[:2] {
		body := part[strings.LastIndex(part, "\nfunc "):]
		if !strings.Contains(body, "t.lose(") {
			t.Errorf("a link ends and nobody notes who loses by it:%s", body)
		}
	}
}
