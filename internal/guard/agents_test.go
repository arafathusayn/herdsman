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

// networkReachers start gh, or let Git ask a remote.
var networkReachers = []string{"internal/daemon", "internal/doctor", "internal/landing/github", "internal/suggest", "internal/watch"}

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
			if strings.Contains(string(text), rootModule+"/internal/agenttest\"") {
				t.Errorf("%s: only a test may import agenttest, which takes the real keychain away", file)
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

// ownEnvironment are the packages that give each herdsman they start a list of variables of
// their own, without those of the caller.
var ownEnvironment = []string{"acceptance/up", "sdk/conformance/daemon"}

// What agenttest.Main sets for Git does not reach a herdsman with an environment of its
// own, so these packages put it in there.
func TestAHerdsmanWithItsOwnEnvironmentKeepsGitLocal(t *testing.T) {
	for _, dir := range append([]string{"acceptance/service"}, ownEnvironment...) {
		full := filepath.Join(repoRoot, dir)
		if !inTests(t, full, "agenttest.GitSettings()") && !inTests(t, full, `"GIT_ALLOW_PROTOCOL=file"`) {
			t.Errorf("%s: Git in a herdsman that it starts can reach the network", dir)
		}
	}
}

// A herdsman that a test builds is a program of its own: no stand-in reaches it, and on
// macOS it asks the real keychain for what the caller's HERDSMAN_SECRETS lists. So each
// package that builds one, in every module and behind every build tag, takes it out.
func TestABuiltHerdsmanGetsNoSecretReferences(t *testing.T) {
	var builders []string
	for _, top := range []string{"acceptance", "bench", "cmd", "examples", "internal", "sdk"} {
		err := filepath.WalkDir(filepath.Join(repoRoot, top), func(file string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(file, "_test.go") {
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
			built := strings.Contains(string(text), `"go", "build"`) &&
				(strings.Contains(string(text), `cmd/herdsman"`) || dir == "cmd/herdsman")
			if built && !slices.Contains(builders, dir) && dir != "internal/guard" {
				builders = append(builders, dir)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(builders) < 5 {
		t.Errorf("only %v build herdsman; this test looks for the wrong words", builders)
	}
	for _, dir := range builders {
		full := filepath.Join(repoRoot, dir)
		if !guardsAgents(t, full) && !inTests(t, full, "os.Unsetenv(secrets.RefsVariable)") &&
			!inTests(t, full, `kv, secretsVariable+"="`) && !slices.Contains(ownEnvironment, dir) {
			t.Errorf("%s: a herdsman that it starts gets the caller's HERDSMAN_SECRETS", dir)
		}
	}
}

// Every package whose tests can reach code that starts an agent or gh, lets Git ask a
// remote or reads the keychain runs them through agenttest.Main, which fails when a test runs an
// installed agent or asks for a stored secret.
func TestPackagesThatReachAgentsGuardTheirTests(t *testing.T) {
	guarded := slices.Concat(keychainReaders(t), agentRunners, networkReachers)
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
	return inTests(t, dir, "agenttest.Main(m)")
}

// inTests reports whether a test file of the folder has these words.
func inTests(t *testing.T, dir, words string) bool {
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
		return strings.Contains(string(text), words)
	})
}
