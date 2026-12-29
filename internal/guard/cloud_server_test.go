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
)

func TestTheCloudsServerHasItsOwnLayers(t *testing.T) {
	const people = "internal/cloud/people"
	importsOnly(t, "cloud/privatefile")
	importsOnly(t, "cloud/guard", "internal/cloud/access", people)
	importsOnly(t, "cloud/decision", "internal/cloud/access", "internal/cloud/audit", "internal/cloud/id", people)
	importsOnly(t, "cloud/directory", "internal/cloud/access", "internal/cloud/decision", "internal/cloud/id", people)
	importsOnly(t, "cloud/adapter/kinds", "internal/cloud/graph", "internal/cloud/ontology")
	importsOnly(t, "cloud/surface/rpc", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/guard", people, "sdk/cloud", "sdk/cloud/v1beta1", "sdk/rpc")
	importsOnly(t, "cloud/intake", "internal/cloud/access", "internal/cloud/adapter/otlplogs", "internal/cloud/guard", people, "internal/cloud/usage")
	importsOnly(t, "cloud/server", "internal/cloud/guard", people)
	importsOnly(t, "cloud/installation", "internal/cloud/origin", "internal/cloud/privatefile", "internal/cloud/receipt", "internal/cloud/sqlite")
}

// cloudServer are the packages that only a server of the Cloud needs.
var cloudServer = []string{"internal/cloud/guard", "internal/cloud/intake", "internal/cloud/server", "internal/cloud/installation", "internal/cloud/sqlite", "internal/cloud/decision", "internal/cloud/directory", "internal/cloud/surface/rpc"}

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
