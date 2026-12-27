package guard

import (
	"path/filepath"
	"strings"
	"testing"
)

// The usage package owns the interfaces, and the packages around it meet them.
func TestUsageCoreImportsNoneOfItsAdapters(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal", "usage", "*.go"))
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
				t.Errorf("%s imports %s; the packages around internal/usage import it, and only internal/daemon joins them", file, imported)
			}
		}
	}
}
