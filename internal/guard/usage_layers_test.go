package guard

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// These packages own their interfaces, and the packages around them meet them.
func TestUsageCoreImportsNoneOfItsAdapters(t *testing.T) {
	for _, core := range []string{"usage", "identity", "otlp"} {
		importsOnly(t, core)
	}
}

// The rules for sending know the events and nothing of how they are kept or sent.
// Its adapters do not know each other, and only the queue knows the database.
func TestUsageSendingImportsNoneOfItsAdapters(t *testing.T) {
	importsOnly(t, "usage/send", "internal/usage")
	importsOnly(t, "usage/send/otlphttp", "internal/usage", "internal/usage/send", "internal/otlp")
	importsOnly(t, "usage/send/storequeue", "internal/usage", "internal/usage/send", "internal/usage/outbox", "internal/daemon/store")
}

// How a tool is made to report, and the question about a sandbox, know nothing of
// each other or of who starts the tool. Only the command and the daemon join them.
func TestUsageStartsImportNoneOfTheirCallers(t *testing.T) {
	importsOnly(t, "usage/attach")
	importsOnly(t, "usage/sandboxpolicy")
	importsOnly(t, "usage/toolfiles", "internal/usage/attach")
}

// importsOnly checks that a package imports no other package of herdsman than these.
func importsOnly(t *testing.T, core string, allowed ...string) {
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
			if own, ours := strings.CutPrefix(imported, rootModule+"/"); ours && !slices.Contains(allowed, own) {
				t.Errorf("%s imports %s; the packages around internal/%s import it, and only internal/daemon joins them", file, imported, core)
			}
		}
	}
}
