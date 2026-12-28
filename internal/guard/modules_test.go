package guard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/version"
)

// manifestRow matches one module row of MODULES.md: name, path, kind, target.
var manifestRow = regexp.MustCompile("(?m)^\\| ([a-z-]+) \\| `([^`]+)` \\| ([A-Za-z]+) \\| `make (check-[a-z-]+)` \\|")

func readRepoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repoRoot, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestManifestListsEveryModule(t *testing.T) {
	rows := manifestRow.FindAllStringSubmatch(readRepoFile(t, "MODULES.md"), -1)
	var paths, targets, goPaths []string
	for _, row := range rows {
		paths = append(paths, row[2])
		targets = append(targets, row[4])
		if row[3] == "Go" {
			goPaths = append(goPaths, row[2])
		}
	}
	wantPaths := []string{".", "sdk", "sdk/conformance", "sdk/ts", "web"}
	if !slices.Equal(paths, wantPaths) {
		t.Fatalf("MODULES.md paths %v, want %v", paths, wantPaths)
	}
	wantTargets := []string{"check-root", "check-sdk", "check-conformance", "check-sdk-ts", "check-web"}
	if !slices.Equal(targets, wantTargets) {
		t.Fatalf("MODULES.md targets %v, want %v", targets, wantTargets)
	}

	makefile := readRepoFile(t, "Makefile")
	push := readRepoFile(t, ".github/scripts/check-push.sh")
	for _, target := range targets {
		if !strings.Contains(makefile, "\n"+target+":") {
			t.Errorf("Makefile has no %s target", target)
		}
		// The parts of check-root run at the same time there.
		if target != "check-root" && !strings.Contains(push, " "+target+" ") && !strings.Contains(push, " "+target+";") {
			t.Errorf("check-push does not run make %s", target)
		}
	}
	for line := range strings.Lines(makefile) {
		parts, ok := strings.CutPrefix(line, "check-root: ")
		for _, part := range strings.Fields(strings.Replace(parts, " test ", " test-slow test-rest ", 1)) {
			if ok && !regexp.MustCompile(`make [a-z -]*\b`+part+`\b`).MatchString(push) {
				t.Errorf("check-push does not run make %s", part)
			}
		}
	}

	work := readRepoFile(t, "go.work")
	for _, goPath := range goPaths {
		use := "./" + goPath
		if goPath == "." {
			use = "."
		}
		if !slices.Contains(strings.Fields(work), use) {
			t.Errorf("go.work does not use %s", use)
		}
	}
}

// workflowRuns reports whether a step runs exactly the given make target.
func workflowRuns(workflow, target string) bool {
	for line := range strings.Lines(workflow) {
		if strings.TrimSpace(line) == "run: make "+target {
			return true
		}
	}
	return false
}

func TestWorkflowRunsMatchesTheWholeTarget(t *testing.T) {
	workflow := "    steps:\n      - name: Check\n        run: make check-sdk-ts\n"
	if workflowRuns(workflow, "check-sdk") {
		t.Error("check-sdk matched a job that runs check-sdk-ts")
	}
	if !workflowRuns(workflow, "check-sdk-ts") {
		t.Error("check-sdk-ts did not match its own job")
	}
}

// The Go module and the TypeScript package are one SDK: both carry the version
// that the daemon and `spec cli` report.
func TestSDKPackagesCarryOneReleasedVersion(t *testing.T) {
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "sdk/ts/package.json")), &pkg); err != nil {
		t.Fatal(err)
	}
	if pkg.Version != version.Version {
		t.Errorf("sdk/ts/package.json has %s, sdk/version has %s", pkg.Version, version.Version)
	}
	if !regexp.MustCompile(`^[1-9][0-9]*\.[0-9]+\.[0-9]+$`).MatchString(version.Version) {
		t.Errorf("sdk/version is %q, not a released version", version.Version)
	}
}

// The root module reaches the SDK through its replace line. This import is also
// what keeps that require line when go mod tidy runs.
func TestRootResolvesSDK(t *testing.T) {
	if version.Version == "" {
		t.Fatal("sdk/version.Version is empty")
	}
}
