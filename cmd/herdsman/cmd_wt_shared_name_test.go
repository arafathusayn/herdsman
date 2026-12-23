package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// namesakeTrees makes two worktrees whose folders are both named foo: one that
// git made, listed first, and the task foo's own.
func namesakeTrees(t *testing.T) (repo, stray, own string) {
	t.Helper()
	repo = worktreeRepo(t)
	stray = filepath.Join(filepath.Dir(repo), "stray", "foo")
	if out, err := exec.Command("git", "-C", repo, "worktree", "add", "-q", "-b", "stray/foo", stray).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	out, errOut, code := call(t, "new", "foo", "--no-setup", "--json")
	var made struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(out), &made); code != 0 || err != nil || made.Path == "" {
		t.Fatalf("%d %v %s %s", code, err, out, errOut)
	}
	return repo, stray, made.Path
}

func gone(path string) bool {
	_, err := os.Lstat(path)
	return os.IsNotExist(err)
}

func TestCleanAndPruneActOnTheTreeTheirPlanNamed(t *testing.T) {
	for name, args := range map[string]func(own string) []string{
		"clean":     func(own string) []string { return []string{"clean", own, "-y"} },
		"clean all": func(string) []string { return []string{"clean", "--all", "-y"} },
		"prune":     func(string) []string { return []string{"prune", "--min-age", "0s"} },
	} {
		t.Run(name, func(t *testing.T) {
			repo, stray, own := namesakeTrees(t)
			if _, errOut, code := call(t, "clean", "foo", "-y"); code != 1 || !strings.Contains(errOut, stray) || !strings.Contains(errOut, own) || gone(stray) || gone(own) {
				t.Fatalf("a shared name: %d %s", code, errOut)
			}
			out, errOut, code := call(t, args(own)...)
			if code != 0 || !gone(own) || gone(stray) {
				t.Fatalf("%d %s %s", code, out, errOut)
			}
			branches, err := exec.Command("git", "-C", repo, "branch", "--format=%(refname:short)").Output()
			if err != nil || strings.Join(strings.Fields(string(branches)), " ") != "main stray/foo" {
				t.Fatalf("%q %v", branches, err)
			}
		})
	}
}

const plannedFoo = `{"plans":[{"task":"foo","branch":"b/foo","path":"/w/b/foo","head":"abc","identity":{"git_dir":"/g/foo","made":"then","root":"/w/b/foo"}}]}`

func TestDownStopsAndFreesTheTreeItsPlanNamed(t *testing.T) {
	// An older daemon's plan has no identity.
	for _, identity := range []string{`"identity":{"git_dir":"/g/foo","made":"then","root":"/w/b/foo"},`, ``} {
		calls := stubWorktree(t, map[string]string{
			"CleanPlan":    plannedFoo,
			"TeardownPlan": `{"plans":[{"task":"foo","worktree":"/w/b/foo",` + identity + `"lines":[]}],"hooks":true}`,
			"Teardown":     `{"reports":[{"task":"foo","outcomes":[]}]}`,
			"Clean":        `{"reports":[{"task":"foo"}]}`,
		})
		if code, _, errText := runVerb(runDown, "/w/b/foo", "-y"); code != 0 {
			t.Fatalf("%d %s", code, errText)
		}
		if got := (*calls)[1].body["selector"]; got != "/w/b/foo" {
			t.Errorf("the stop was planned for %q", got)
		}
		want := []any{map[string]any{"task": "foo", "branch": "b/foo", "path": "/w/b/foo", "head": "abc", "identity": map[string]any{"git_dir": "/g/foo", "made": "then", "root": "/w/b/foo"}}}
		if got := (*calls)[3].body["trees"]; !reflect.DeepEqual(got, want) {
			t.Errorf("trees %v", got)
		}
	}
}

func TestDownStopsNothingWhenTheStopIsForAnotherTree(t *testing.T) {
	for _, plans := range []string{
		`[{"task":"foo","worktree":"/w/a/foo","lines":[]}]`,
		`[{"task":"bar","worktree":"/w/b/foo","lines":[]}]`,
		`[{"task":"foo","worktree":"/w/b/foo","identity":{"git_dir":"/g/foo1","made":"then","root":"/w/b/foo"},"lines":[]}]`,
		`[]`,
	} {
		calls := stubWorktree(t, map[string]string{"CleanPlan": plannedFoo, "TeardownPlan": `{"plans":` + plans + `,"hooks":true}`})
		code, _, errText := runVerb(runDown, "/w/b/foo", "-y")
		if code != 1 || !strings.Contains(errText, "/w/b/foo") || len(*calls) != 2 {
			t.Errorf("%s: %d %q %+v", plans, code, errText, *calls)
		}
	}
}

func TestAPlanIDCoversTheTree(t *testing.T) {
	id := func(path, gitDir string) string {
		return teardownPlanID([]json.RawMessage{json.RawMessage(`{"task":"foo","worktree":"` + path + `","identity":{"git_dir":"` + gitDir + `"},"lines":[]}`)})
	}
	if id("/w/a/foo", "/g/foo") == id("/w/b/foo", "/g/foo") || id("/w/b/foo", "/g/foo") == id("/w/b/foo", "/g/foo1") {
		t.Error("one consent covers two trees")
	}
}

func TestFormTargetsTellNamesakesApart(t *testing.T) {
	old := formList
	t.Cleanup(func() { formList = old })
	formList = func(listRequest) (listResult, []byte, error) {
		return listResult{Rows: []listRow{{Task: "foo", Path: "/w/a/foo"}, {Task: "bar", Path: "/w/bar"}, {Task: "foo", Path: "/w/b/foo"}}}, nil, nil
	}
	if got := formTargets(); !reflect.DeepEqual(got, []string{"/w/a/foo", "bar", "/w/b/foo"}) {
		t.Errorf("got %q", got)
	}
}
