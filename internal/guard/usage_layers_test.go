package guard

import (
	"io/fs"
	"os"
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

// The file of the sessions knows the rules and SQLite, and nothing of the outbox.
func TestUsageFileKnowsOnlyTheRules(t *testing.T) {
	importsOnly(t, "usage/localfile", "internal/usage", "internal/sqlitefile")
}

// Nothing in the program opens the file of the sessions yet. Whoever does it first has to
// decide which sessions still run after a start, and removes this test.
func TestNobodyOpensTheFileOfTheUsageSessions(t *testing.T) {
	files := 0
	for _, root := range []string{"internal", "cmd", "sdk"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, root), func(path string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			file, err := filepath.Rel(repoRoot, path)
			if err != nil {
				return err
			}
			files++
			imports, err := fileImports(repoRoot, file)
			if slices.Contains(imports, rootModule+"/internal/usage/localfile") {
				t.Errorf("%s has the file of the usage sessions", file)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if files == 0 {
		t.Error("no files, so this test looks at nothing")
	}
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
	readsAndWritesNothing(t, "usage/report")
}

// The rules about usage per project get the time, the folders and the answers of the
// Cloud as values.
func TestProjectUsageRulesReachNothing(t *testing.T) {
	importsOnly(t, "usage/projects", "internal/usage")
	for _, path := range readsAndWritesNothing(t, "usage/projects") {
		source, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(source), "time.Now") || strings.Contains(string(source), "time.Since") {
			t.Errorf("%s reads a clock; the time comes in as a value", path)
		}
	}
}

// readsAndWritesNothing checks that a package has nothing to reach a file or the network
// with, and returns its files without the tests.
func readsAndWritesNothing(t *testing.T, core string) (out []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(repoRoot, "internal", core, "*.go"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no files: %v", err)
	}
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		out = append(out, path)
		imports, err := fileImports(".", filepath.ToSlash(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, imported := range imports {
			outside, _, _ := strings.Cut(imported, "/")
			if slices.Contains([]string{"bufio", "encoding", "flag", "io", "net", "os", "path"}, outside) {
				t.Errorf("%s imports %s; the rules in internal/%s read and write nothing", path, imported, core)
			}
		}
	}
	return out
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
