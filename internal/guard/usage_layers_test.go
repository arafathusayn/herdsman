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

// How a tool is made to report knows nothing of who starts the tool.
func TestUsageStartsImportNoneOfTheirCallers(t *testing.T) {
	importsOnly(t, "usage/attach")
	importsOnly(t, "usage/toolfiles", "internal/usage/attach")
}

// A check of the doctor knows the answers that it judges, and nothing of the machine
// that they come from.
func TestUsageDoctorImportsNoneOfItsAdapters(t *testing.T) {
	importsOnly(t, "usage/doctor")
	importsOnly(t, "usage/doctor/checks", "internal/usage/doctor", "sdk/daemon/v1")
}

// The rules of the weekly report know neither a file nor a format nor the command,
// and nothing of what sends the reports: the Collector's file is all they share. Its
// adapters do not know each other.
func TestUsageReportImportsNoneOfItsAdapters(t *testing.T) {
	importsOnly(t, "usage/report")
	importsOnly(t, "usage/report/collectorfile", "internal/usage/report")
	importsOnly(t, "usage/report/staffcsv")
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal/usage/report/*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		imports, err := fileImports(".", filepath.ToSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, imported := range imports {
			outside, _, _ := strings.Cut(imported, "/")
			if !strings.HasSuffix(path, "_test.go") && slices.Contains([]string{"bufio", "encoding", "flag", "io", "net", "os", "path"}, outside) {
				t.Errorf("%s imports %s; the rules of the report read and write nothing", path, imported)
			}
		}
	}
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
				t.Errorf("%s imports %s; the packages around internal/%s import it, and only internal/daemon and cmd/herdsman join them", file, imported, core)
			}
		}
	}
}
