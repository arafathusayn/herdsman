package usage_test

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The rules know no adapter, no database and no HTTP. The adapter knows the rules and
// how OTLP is written, and nothing of who sent a request.
func TestTheDirectionOfImports(t *testing.T) {
	const module = "github.com/arafathusayn/herdsman/"
	for dir, may := range map[string][]string{
		".":                   nil,
		"memory":              {"internal/cloud/usage"},
		"usagetest":           {"internal/cloud/usage"},
		"../adapter/otlplogs": {"internal/cloud/usage", "internal/otlp"},
	} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: %d files, %v", dir, len(files), err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, each := range parsed.Imports {
				path, err := strconv.Unquote(each.Path.Value)
				if err != nil {
					t.Fatal(err)
				}
				first, _, _ := strings.Cut(path, "/")
				ours, inside := strings.CutPrefix(path, module)
				if inside && !slices.Contains(may, ours) || !inside && strings.Contains(first, ".") {
					t.Errorf("%s imports %s", file, path)
				}
				if dir == "." && (path == "net/http" || path == "database/sql" || path == "encoding/json") {
					t.Errorf("%s imports %s", file, path)
				}
			}
		}
	}
}
