package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

type failingStream struct{}

func (failingStream) Read([]byte) (int, error)  { return 0, errors.New("broken") }
func (failingStream) Write([]byte) (int, error) { return 0, errors.New("broken") }

func onATerminal(t *testing.T) {
	t.Helper()
	old := stdinIsTerminal
	t.Cleanup(func() { stdinIsTerminal = old })
	stdinIsTerminal = func(any) bool { return true }
}

func TestAHookOnlyPlanAsksAboutTheHooks(t *testing.T) {
	onATerminal(t)
	calls := stubWorktree(t, map[string]string{"TeardownPlan": hookOnlyPlan})
	var stdout, stderr bytes.Buffer
	if code := runTeardown([]string{"a"}, strings.NewReader("n\n"), &stdout, &stderr); code != 0 {
		t.Fatalf("code = %d", code)
	}
	if !strings.Contains(stdout.String(), "run the teardown hooks?") || len(*calls) != 1 {
		t.Fatalf("out = %q, calls = %+v", stdout.String(), *calls)
	}
}

func TestAHookOnlyPlanWithoutApprovalStaysOneJSONDocument(t *testing.T) {
	stubWorktree(t, map[string]string{"TeardownPlan": hookOnlyPlan})
	code, out, _ := runVerb(runTeardown, "a", "--json")
	if code != 0 || !json.Valid([]byte(out)) {
		t.Fatalf("code = %d, out = %q", code, out)
	}
}

func TestTeardownJSONCarriesTheWarnings(t *testing.T) {
	const skipped = `"warnings":["skipped /tmp/app: not this one"]`
	stops := strings.TrimSuffix(stopPlan, "}") + "," + skipped + "}"
	for name, test := range map[string]struct {
		plan string
		args []string
		want []string
	}{
		"nothing to stop": {`{"plans":[],` + skipped + `}`, []string{"--all"}, []string{"skipped /tmp/app: not this one"}},
		"after a stop":    {stops, []string{"a", "-y"}, []string{"skipped /tmp/app: not this one"}},
		"hooks not run":   {hookOnlyPlan, []string{"a"}, []string{"nothing to stop, and the teardown hooks did not run: pass -y to run them"}},
		"none":            {stopPlan, []string{"a", "-y"}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			stubWorktree(t, map[string]string{"TeardownPlan": test.plan, "Teardown": `{"reports":[{"task":"a"}]}`})
			code, out, stderr := runVerb(runTeardown, append(test.args, "--json")...)
			var got struct {
				Warnings []string `json:"warnings"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || got.Warnings == nil || !slices.Equal(got.Warnings, test.want) {
				t.Fatalf("code = %d, out = %q, %v", code, out, err)
			}
			for _, warning := range test.want {
				if !strings.Contains(stderr, warning) {
					t.Errorf("stderr = %q", stderr)
				}
			}
		})
	}
}

func TestATeardownQuestionThatCannotBeReadFails(t *testing.T) {
	onATerminal(t)
	stubWorktree(t, map[string]string{"TeardownPlan": stopPlan})
	var stdout, stderr bytes.Buffer
	if code := runTeardown([]string{"a"}, failingStream{}, &stdout, &stderr); code != 1 {
		t.Fatalf("code = %d", code)
	}
}

func TestAPlanItCannotDecodeIsSkipped(t *testing.T) {
	stubWorktree(t, map[string]string{"TeardownPlan": `{"plans":["not a plan"]}`})
	code, out, _ := runVerb(runTeardown, "a", "-y")
	if code != 0 || !strings.Contains(out, "nothing to stop") {
		t.Fatalf("code = %d, out = %q", code, out)
	}
}

func TestTeardownJSONThatCannotBeWrittenFails(t *testing.T) {
	var stderr bytes.Buffer
	if code := writeTeardownJSON(failingStream{}, teardownPlans{}, nil, &stderr); code != 1 {
		t.Fatalf("code = %d", code)
	}
}

func TestTeardownJSONReportsAFailedTask(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := writeTeardownJSON(&stdout, teardownPlans{}, []teardownReport{{Task: "a", Error: "x"}}, &stderr); code != 1 {
		t.Fatalf("code = %d", code)
	}
}
