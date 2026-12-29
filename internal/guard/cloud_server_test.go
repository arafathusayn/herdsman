package guard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTheCloudsServerHasItsOwnLayers(t *testing.T) {
	const people = "internal/cloud/people"
	importsOnly(t, "cloud/privatefile")
	importsOnly(t, "cloud/guard", people)
	importsOnly(t, "cloud/intake", "internal/cloud/access", "internal/cloud/adapter/otlplogs", "internal/cloud/guard", people, "internal/cloud/usage")
	importsOnly(t, "cloud/server", "internal/cloud/guard", people)
	importsOnly(t, "cloud/installation", "internal/cloud/origin", "internal/cloud/privatefile", "internal/cloud/receipt", "internal/cloud/sqlite")
}

// cloudServer are the packages that only a server of the Cloud needs.
var cloudServer = []string{"internal/cloud/guard", "internal/cloud/intake", "internal/cloud/server", "internal/cloud/installation", "internal/cloud/sqlite"}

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
