package guard

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The rules of the sign-in know no provider, no database and no request.
func TestCloudPeopleImportNoneOfTheirAdapters(t *testing.T) {
	importsOnly(t, "idtoken")
	importsOnly(t, "cloud/origin")
	importsOnly(t, "cloud/people", "internal/cloud/origin")
	importsOnly(t, "cloud/people/memory", "internal/cloud/people")
	importsOnly(t, "cloud/adapter/googleid", "internal/cloud/people", "internal/idtoken")
	importsOnly(t, "cloud/adapter/systemclock", "internal/sys")
	importsOnly(t, "cloud/adapter/peoplechange", "internal/cloud/change", "internal/cloud/graph", "internal/cloud/id", "internal/cloud/operation", "internal/cloud/people", "internal/cloud/receipt")
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal/cloud/people/*.go"))
	if err != nil || len(files) == 0 {
		t.Fatal("no files", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		imports, err := fileImports(".", filepath.ToSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, imported := range imports {
			if slices.Contains([]string{"database/sql", "fmt", "io", "log", "log/slog", "net", "net/http", "os"}, imported) {
				t.Errorf("%s imports %s; the rules of the sign-in ask, read, print and store nothing themselves", path, imported)
			}
		}
	}
}
