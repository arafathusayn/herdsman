package guard

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const shardScript = ".github/scripts/test-shards.sh"

// slowPackages is what the Makefile gives to test-slow.
func slowPackages(t *testing.T) []string {
	t.Helper()
	for line := range strings.Lines(readRepoFile(t, "Makefile")) {
		if list, ok := strings.CutPrefix(line, "SLOW_TESTS := "); ok {
			return strings.Fields(list)
		}
	}
	t.Fatal("the Makefile has no SLOW_TESTS")
	return nil
}

// test-slow and test-rest together run each package once.
func TestEveryPackageIsInOnePartOfTheTests(t *testing.T) {
	const module = "example.com/m"
	slow := slowPackages(t)
	listed, want := []string{module}, []string{module}
	for _, p := range slow {
		if found, err := filepath.Glob(filepath.Join("..", "..", p, "*_test.go")); err != nil || len(found) == 0 {
			t.Errorf("SLOW_TESTS names %s, which has no tests (%v)", p, err)
		}
		// A package below a slow one and one with a longer name are not slow.
		listed = append(listed, module+"/"+p, module+"/"+p+"/below", module+"/"+p+"x")
		want = append(want, module+"/"+p+"/below", module+"/"+p+"x")
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	fake := "#!/bin/bash\nif [ \"$1\" = list ]; then printf '%s\\n' " + strings.Join(listed, " ") + "; else echo \"$*\" >>'" + calls + "'; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_PART", "")
	files := map[string]string{"go.mod": "module " + module + "\n\ngo 1.27\n", shardScript: "echo slow \"$@\" >>'" + calls + "'\n"}
	if out, err := runMakeTarget(t, "test", files); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := "slow " + strings.Join(slow, " ") + "\ntest -race -count=1 -timeout=40m " + strings.Join(want, " ") + "\n"; string(got) != want {
		t.Errorf("make test ran\n%swant\n%s", got, want)
	}

	// CI leaves the slow part out of one job only because another runs it.
	workflow := readRepoFile(t, ".github/workflows/tests.yml")
	root, split := workflowJob(t, workflow, "root"), workflowJob(t, workflow, "slow-tests")
	if !strings.Contains(root, "TEST_PART: rest") || !workflowRuns(split, "test-slow") {
		t.Error("tests.yml does not run the slow tests in slow-tests and the others in root")
	}
	if a, b := matrixLine(root), matrixLine(split); a == "" || a != b {
		t.Errorf("root runs on %q and slow-tests on %q", a, b)
	}
	if strings.Contains(split, " if:") || strings.Contains(split, "continue-on-error") {
		t.Error("slow-tests can be left out or fail unnoticed")
	}
	if strings.Contains(readRepoFile(t, ".github/workflows/release.yml"), "TEST_PART") {
		t.Error("release.yml runs only a part of the tests")
	}
}

// workflowJob is the text of one job.
func workflowJob(t *testing.T, workflow, name string) string {
	t.Helper()
	_, job, ok := strings.Cut(workflow, "\n  "+name+":\n")
	if !ok {
		t.Fatalf("no job %s", name)
	}
	if end := regexp.MustCompile(`(?m)^  [a-z]`).FindStringIndex(job); end != nil {
		job = job[:end[0]]
	}
	return job
}

func matrixLine(job string) string {
	for line := range strings.Lines(job) {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, "os: ") {
			return line
		}
	}
	return ""
}

// A split run fails when a test fails and when a test did not run.
func TestSplitTestsAreAllRun(t *testing.T) {
	script, err := filepath.Abs(filepath.Join("..", "..", filepath.FromSlash(shardScript)))
	if err != nil {
		t.Fatal(err)
	}
	const passing = "func TestA(t *testing.T) { t.Run(\"sub\", func(t *testing.T) {}) }\nfunc TestB(t *testing.T) { print(\"no line end\") }\nfunc TestC(t *testing.T) {}\nfunc FuzzD(f *testing.F) { f.Fuzz(func(*testing.T, []byte) {}) }\n"
	for name, c := range map[string]struct {
		body string
		want []string
		fail bool
	}{
		"all pass":                {body: passing, want: []string{"ok    p"}},
		"one fails":               {body: passing + "func TestE(t *testing.T) { t.Fatal(\"broken here\") }\n", want: []string{"FAIL  p", "broken here", "test-shards: failed"}, fail: true},
		"one ends the rest":       {body: passing + "func TestE(t *testing.T) { os.Exit(0) }\nfunc TestF(t *testing.T) {}\n", want: []string{"FAIL  p"}, fail: true},
		"the last one ends early": {body: "func TestE(t *testing.T) { os.Exit(0) }\n", want: []string{"FAIL  p", "TestE"}, fail: true},
		"one prints a result":     {body: "func TestE(t *testing.T) { print(\"--- PASS: TestF (0.00s)\\n\") }\nfunc TestÉ(t *testing.T) {}\n", want: []string{"p.0: 1 tests", "p.1: 1 tests"}},
		"one is skipped":          {body: passing + "func TestE(t *testing.T) { t.Skip(\"why\") }\n", want: []string{"skipped: TestE"}},
		"no tests":                {body: "", want: []string{"p has no tests"}, fail: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, filepath.Join(dir, "go.mod"), "module m\n\ngo 1.27\n")
			writeFile(t, filepath.Join(dir, "p", "p_test.go"), "package p\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ = os.Exit\nvar _ testing.TB\n\n"+c.body)
			cmd := exec.Command("bash", script, "p")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "TEST_SHARDS=2", "TEST_JOBS=2")
			out, err := cmd.CombinedOutput()
			if (err != nil) != c.fail {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, want := range c.want {
				if !strings.Contains(string(out), want) {
					t.Errorf("the output lacks %q:\n%s", want, out)
				}
			}
		})
	}
}
