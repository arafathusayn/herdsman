package guard

import (
	"path/filepath"
	"strings"
	"testing"
)

// These packages own their interfaces, and the packages around them meet them.
func TestUsageCoreImportsNoneOfItsAdapters(t *testing.T) {
	for _, core := range []string{"usage", "identity"} {
		importsNothingOfHerdsman(t, core)
	}
}

func importsNothingOfHerdsman(t *testing.T, core string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal", core, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files: %v", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := filepath.Rel(repoRoot, path)
		if err != nil {
			t.Fatal(err)
		}
		imports, err := fileImports(repoRoot, file)
		if err != nil {
			t.Fatal(err)
		}
		for _, imported := range imports {
			if strings.HasPrefix(imported, rootModule+"/") {
				t.Errorf("%s imports %s; the packages around internal/%s import it, and only internal/daemon joins them", file, imported, core)
			}
		}
	}
}
