package main

import (
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"
)

// checkJSONWarnings runs a verb with --json and wants these warnings in its
// document, as a list even when empty, and each of them once on stderr.
func checkJSONWarnings(t *testing.T, run func([]string, io.Reader, io.Writer, io.Writer) int, args []string, wantCode int, want []string) {
	t.Helper()
	code, out, stderr := runVerb(run, append(args, "--json")...)
	var got struct {
		Warnings []string `json:"warnings"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != wantCode || got.Warnings == nil || !slices.Equal(got.Warnings, want) {
		t.Fatalf("code = %d, out = %q, %v", code, out, err)
	}
	for _, warning := range want {
		if strings.Count(stderr, "herdsman: warning: "+warning+"\n") != 1 {
			t.Errorf("stderr = %q", stderr)
		}
	}
}

func TestCleanJSONCarriesTheWarnings(t *testing.T) {
	const skipped = "skipped /tmp/app: not this one"
	for name, test := range map[string]struct {
		plan string
		args []string
		want []string
	}{
		"nothing to clean": {`{"plans":[],"warnings":["` + skipped + `"]}`, []string{"--all"}, []string{skipped}},
		"after a clean":    {`{"plans":[{"task":"a"}],"warnings":["` + skipped + `"]}`, []string{"--all", "-y"}, []string{skipped}},
		"none":             {safeCleanPlan, []string{"a", "-y"}, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			stubWorktree(t, map[string]string{"CleanPlan": test.plan, "Clean": `{"reports":[{"task":"a"}]}`})
			checkJSONWarnings(t, runClean, test.args, 0, test.want)
		})
	}
}

func TestPruneJSONCarriesTheWarnings(t *testing.T) {
	const unread = "merged pull requests are not considered: no network"
	for name, test := range map[string]struct {
		plan string
		args []string
		want []string
	}{
		"nothing to prune": {`{"plans":[],"warnings":["` + unread + `"]}`, nil, []string{unread}},
		"a dry run":        {`{"plans":[{"task":"a"}],"warnings":["` + unread + `"]}`, []string{"--dry-run"}, []string{unread}},
		"after a prune":    {`{"plans":[{"task":"a"}],"warnings":["` + unread + `"]}`, nil, []string{unread}},
		"none":             {safeCleanPlan, nil, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			stubWorktree(t, map[string]string{"CleanPlan": test.plan, "Clean": `{"reports":[{"task":"a"}]}`})
			checkJSONWarnings(t, runPrune, test.args, 0, test.want)
		})
	}
}

func TestDownJSONSaysWhatWasStoppedWhenTheCleanFails(t *testing.T) {
	stopped := `{"reports":[{"task":"a","outcomes":[{"kind":"process","id":"5","result":"stopped"}]}]}`
	for name, clean := range map[string]string{"the clean fails": "", "the clean works": `{"reports":[{"task":"a"}]}`} {
		t.Run(name, func(t *testing.T) {
			replies := map[string]string{"CleanPlan": safeCleanPlan, "TeardownPlan": stopPlan, "Teardown": stopped}
			wantCode, wantError := 1, "no reply for Clean"
			if clean != "" {
				replies["Clean"], wantCode, wantError = clean, 0, ""
			}
			stubWorktree(t, replies)
			code, out, stderr := runVerb(runDown, "a", "-y", "--json")
			if code != wantCode || !strings.Contains(stderr, wantError) {
				t.Fatalf("code = %d, stderr = %q", code, stderr)
			}
			var got struct {
				Teardown struct {
					Reports []teardownReport `json:"reports"`
				} `json:"teardown"`
				Plans   []any   `json:"plans"`
				Reports []any   `json:"reports"`
				Error   *string `json:"error"`
			}
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatalf("%v in %q", err, out)
			}
			if len(got.Teardown.Reports) != 1 || got.Teardown.Reports[0].Outcomes[0].Result != "stopped" || len(got.Plans) != 1 || got.Reports == nil {
				t.Errorf("out = %q", out)
			}
			if (got.Error != nil) != (clean == "") || got.Error != nil && !strings.Contains(*got.Error, wantError) {
				t.Errorf("out = %q", out)
			}
		})
	}
}

func TestDownJSONSaysWhyTheStopRequestFailed(t *testing.T) {
	const failure = "no reply for Teardown"
	stubWorktree(t, map[string]string{"CleanPlan": safeCleanPlan, "TeardownPlan": stopPlan})
	code, out, stderr := runVerb(runDown, "a", "-y", "--json")
	document := decodeOne(t, out)
	reason, _ := document["error"].(string)
	if code != 1 || !strings.Contains(reason, failure) || strings.Count(stderr, failure) != 1 {
		t.Fatalf("code = %d, out = %q, stderr = %q", code, out, stderr)
	}
	// A stop that was tried and failed has its reason in its report.
	stubWorktree(t, map[string]string{"CleanPlan": safeCleanPlan, "TeardownPlan": stopPlan, "Teardown": `{"reports":[{"task":"a","error":"changed"}]}`})
	if code, out, _ := runVerb(runDown, "a", "-y", "--json"); code != 1 || decodeOne(t, out)["error"] != nil {
		t.Fatalf("code = %d, out = %q", code, out)
	}
}

func TestDownJSONCarriesTheWarningsOfBothHalves(t *testing.T) {
	const skipped, running = "skipped /tmp/app: not this one", "the task b still runs process 6; stop that by hand"
	cleanPlan := `{"plans":[{"task":"a"}],"warnings":["` + skipped + `"]}`
	// The stop of one tree repeats what the clean plan said of it.
	stops := strings.TrimSuffix(stopPlan, "}") + `,"warnings":["` + skipped + `","` + running + `"]}`
	for name, test := range map[string]struct {
		clean, stop, stopped string
		args                 []string
		code                 int
		want                 []string
	}{
		"nothing to take down": {`{"plans":[],"warnings":["` + skipped + `"]}`, stopPlan, `{}`, []string{"--all"}, 0, []string{skipped}},
		"a failed stop":        {cleanPlan, stops, `{"reports":[{"task":"a","error":"changed"}]}`, []string{"--all", "-y"}, 1, []string{skipped, running}},
		"after a clean":        {cleanPlan, stops, `{"reports":[{"task":"a"}]}`, []string{"--all", "-y"}, 0, []string{skipped, running}},
		"none":                 {safeCleanPlan, stopPlan, `{"reports":[{"task":"a"}]}`, []string{"a", "-y"}, 0, []string{}},
	} {
		t.Run(name, func(t *testing.T) {
			stubWorktree(t, map[string]string{"CleanPlan": test.clean, "TeardownPlan": test.stop, "Teardown": test.stopped, "Clean": `{"reports":[{"task":"a"}]}`})
			checkJSONWarnings(t, runDown, test.args, test.code, test.want)
		})
	}
}
