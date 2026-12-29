package guard

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The rules about usage in the Cloud know no adapter, no database and no HTTP. The
// adapter that reads OTLP knows the rules, and nothing of who sent a request.
func TestCloudUsageImportsNoneOfItsAdapters(t *testing.T) {
	importsOnly(t, "cloud/usage", "internal/cloud/usage/internal/runname")
	importsOnly(t, "cloud/usage/internal/runname", "internal/cloud/id")
	importsOnly(t, "cloud/usage/memory", "internal/cloud/usage")
	importsOnly(t, "cloud/usage/usagetest", "internal/cloud/usage", "internal/cloud/usage/internal/runname")
	importsOnly(t, "cloud/adapter/otlplogs", "internal/cloud/usage")
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal/cloud/usage/*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	for _, path := range files {
		imports, err := fileImports(".", filepath.ToSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, imported := range imports {
			first, _, _ := strings.Cut(imported, "/")
			if !strings.HasSuffix(path, "_test.go") && slices.Contains([]string{"bufio", "database", "encoding", "flag", "io", "net", "os", "path"}, first) {
				t.Errorf("%s imports %s; the rules read and write nothing", path, imported)
			}
		}
	}
}
