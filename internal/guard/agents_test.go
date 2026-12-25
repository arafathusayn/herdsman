package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// agentRunners start agent programs by name, or ask one for its version.
var agentRunners = []string{"internal/catalog", "internal/commitmsg", "internal/profile", "internal/runtime/core"}

// Every package whose tests can reach code that starts an agent runs them
// through agenttest.Main, which fails when a test runs an installed one.
func TestPackagesThatReachAgentsGuardTheirTests(t *testing.T) {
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
		if !slices.ContainsFunc(agentRunners, func(pkg string) bool { return slices.Contains(deps, rootModule+"/"+pkg) }) {
			continue
		}
		checked++
		if !guardsAgents(t, fields[1]) {
			t.Errorf("%s: its TestMain must end with os.Exit(agenttest.Main(m))", fields[0])
		}
	}
	if checked < len(agentRunners) {
		t.Errorf("only %d packages reach %v; the list names a package that is gone", checked, agentRunners)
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
