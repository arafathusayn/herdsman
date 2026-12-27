package update

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeRuns answers each call with the next line of $FAKE/runs, and repeats the
// last one. The line "error" is a call that fails.
const fakeRuns = `#!/bin/bash
echo "$*" >> "$FAKE/calls"
n=$(wc -l < "$FAKE/calls")
line=$(sed -n "$((n))p" "$FAKE/runs")
[ -n "$line" ] || line=$(tail -1 "$FAKE/runs")
[ "$line" = error ] && exit 1
[ "$line" = none ] || echo "$line"
`

func testedCommit(t *testing.T, runs ...string) (out, calls string, err error) {
	t.Helper()
	fake := t.TempDir()
	for name, body := range map[string]string{"gh": fakeRuns, "runs": strings.Join(runs, "\n") + "\n"} {
		if err := os.WriteFile(filepath.Join(fake, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script, err := filepath.Abs("../../.github/scripts/tested-commit.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/bash", script, "abc")
	cmd.Env = append(os.Environ(), "FAKE="+fake, "PATH="+fake+":"+os.Getenv("PATH"), "GITHUB_REPOSITORY=o/r", "TESTED_PAUSE=0")
	said, err := cmd.CombinedOutput()
	data, _ := os.ReadFile(filepath.Join(fake, "calls"))
	return string(said), string(data), err
}

func TestOnlyACommitThatPassedOnMainIsReleased(t *testing.T) {
	const passed = "abc main completed success https://x"
	for name, c := range map[string]struct {
		runs []string
		says string
		ok   bool
	}{
		"passed":                    {[]string{passed}, "passed on main", true},
		"still running, then green": {[]string{"none", "abc main queued null u", "error", "abc main in_progress null u", passed}, "passed on main", true},
		"GitHub often unreachable":  {[]string{"error", "abc main queued null u", "error", "error", "abc main queued null u", "error", "abc main queued null u", "error", "error", passed}, "passed on main", true},
		"the run often not listed":  {[]string{"none", "none", "abc main queued null u", "none", "none", "abc main queued null u", "none", passed}, "passed on main", true},
		"failed":                    {[]string{"abc main completed failure u"}, "ended with: failure", false},
		"cancelled":                 {[]string{"abc main in_progress null u", "abc main completed cancelled u"}, "ended with: cancelled", false},
		"another commit's run":      {[]string{"abd main completed success u"}, "ended with", false},
		"another branch's run":      {[]string{"abc feature completed success u"}, "ended with", false},
		"never on main":             {[]string{"none"}, "no test run", false},
		"GitHub does not answer":    {[]string{"error"}, "does not say", false},
	} {
		t.Run(name, func(t *testing.T) {
			out, calls, err := testedCommit(t, c.runs...)
			if (err == nil) != c.ok || !strings.Contains(out, c.says) {
				t.Errorf("%v\n%s", err, out)
			}
			if want := "repos/o/r/actions/workflows/tests.yml/runs?event=push&branch=main&head_sha=abc"; !strings.Contains(calls, want) {
				t.Errorf("asked %s", calls)
			}
		})
	}
}

// The release builds only after that check, for the commit of the tag, and
// looks for known vulnerabilities itself: they change without a commit.
func TestReleaseReliesOnTheTestsOfItsCommit(t *testing.T) {
	const f = ".github/workflows/release.yml"
	text := repoFile(t, f)
	wantAll(t, f, text, "actions: read", `run: .github/scripts/tested-commit.sh "$GITHUB_SHA"`, "needs: tested")
	vuln, build := strings.Index(text, "run: make vuln"), strings.Index(text, "release-tag.sh build")
	if vuln < 0 || build < vuln {
		t.Errorf("want the advisories before the build; at %d, %d", vuln, build)
	}
	for _, skip := range []string{" if:", "continue-on-error"} {
		if strings.Contains(text, skip) {
			t.Errorf("a step of the release can be left out: %q", skip)
		}
	}
	tests := repoFile(t, ".github/workflows/tests.yml")
	on, _, _ := strings.Cut(tests, "permissions:")
	if !strings.Contains(on, "branches: [main]") || strings.Contains(on, "paths") {
		t.Errorf("tests.yml does not run for each push to main:\n%s", on)
	}
}
