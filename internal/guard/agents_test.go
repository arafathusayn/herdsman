package guard

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// agentRunners start agent programs by name, or ask one for its version.
var agentRunners = []string{"internal/catalog", "internal/commitmsg", "internal/profile", "internal/runtime/core"}

// keychainReaders are the packages that ask the system's keychain for the secrets of
// HERDSMAN_SECRETS. Only agenttest puts another tool in its place outside a test file.
func keychainReaders(t *testing.T) (packages []string) {
	t.Helper()
	for _, top := range []string{"acceptance", "bench", "cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, top), func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return err
			}
			text, err := os.ReadFile(file)
			if err != nil {
				return err
			}
			dir, err := filepath.Rel(repoRoot, filepath.Dir(file))
			if err != nil {
				return err
			}
			if strings.Contains(string(text), "secrets.SetTool(") && dir != "internal/agenttest" {
				t.Errorf("%s: only a test may put another tool in the place of the keychain's", file)
			}
			if strings.Contains(string(text), "secrets.System()") && !slices.Contains(packages, dir) {
				packages = append(packages, dir)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(packages) == 0 {
		t.Error("no package reads the keychain; this test looks for the wrong words")
	}
	return packages
}

// Every package whose tests can reach code that starts an agent or reads the
// keychain runs them through agenttest.Main, which fails when a test runs an
// installed agent or asks for a stored secret.
func TestPackagesThatReachAgentsGuardTheirTests(t *testing.T) {
	guarded := append(keychainReaders(t), agentRunners...)
	cmd := exec.Command("go", "list", "-test", "-f", "{{.ImportPath}}\t{{.Dir}}\t{{join .Deps \" \"}}", "./...")
	cmd.Dir = repoRoot
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v: %s", err, stderr.String())
	}
	checked := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 3 || !strings.HasSuffix(fields[0], ".test") {
			continue
		}
		deps := strings.Fields(fields[2])
		if !slices.ContainsFunc(guarded, func(pkg string) bool { return slices.Contains(deps, rootModule+"/"+pkg) }) {
			continue
		}
		checked++
		if !guardsAgents(t, fields[1]) {
			t.Errorf("%s: its TestMain must end with os.Exit(agenttest.Main(m))", fields[0])
		}
	}
	if checked < len(guarded) {
		t.Errorf("only %d packages reach %v; the list names a package that is gone", checked, guarded)
	}
}

func guardsAgents(t *testing.T, dir string) bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(files, func(file string) bool {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Contains(string(text), "agenttest.Main(m)")
	})
}
