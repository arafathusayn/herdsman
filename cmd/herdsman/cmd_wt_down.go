package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

const downHelp = `usage: herdsman down [<task>|--merged|--route <folder>|--all] [-y] [--force]
                     [--grace <seconds>] [--keep-branch] [--delete-branch] [--archive-only]
                     [--include associated]
                     [--force-irreversible <path>]... [--json]

Stops what a task runs, then frees what it holds, as one plan with one question.
A stop that fails ends the command before anything is removed.

exit codes:
  0  every selected task was stopped and freed
  1  a stop or a clean failed
  2  bad usage, or no terminal to ask on
`

func init() {
	register(command{name: "down", summary: "Stop a task, then free what it holds.", help: downHelp, run: runDown})
}

// teardownPlansFor plans the stop of each tree that a clean plan names. It also
// says whether a teardown would run hooks.
func teardownPlansFor(dir string, trees []cleanPlan) (teardownPlans, error) {
	var all teardownPlans
	for _, tree := range trees {
		planned, err := fetchTeardownPlans(&daemonv1.TeardownPlansRequest{Dir: dir, Selector: cmp.Or(tree.Path, tree.Task)})
		if err != nil {
			return teardownPlans{}, err
		}
		if tree.Path != "" && !stopsOnly(planned.Plans, tree) {
			return teardownPlans{}, fmt.Errorf("%s: the stop was planned for another worktree than %s; nothing was stopped", tree.Task, tree.Path)
		}
		all.Plans = append(all.Plans, planned.Plans...)
		all.Hooks = all.Hooks || planned.Hooks
		all.Warnings = append(all.Warnings, planned.Warnings...)
	}
	return all, nil
}

// stopsOnly says whether the stop was planned for the tree about to be freed. A
// teardown plan carries its tree's path with every link followed, and the tree's
// identity unless an older daemon made it.
func stopsOnly(plans []json.RawMessage, tree cleanPlan) bool {
	var plan teardownPlan
	if len(plans) != 1 || json.Unmarshal(plans[0], &plan) != nil {
		return false
	}
	if plan.Identity != nil && tree.Identity != nil && !sameJSON(plan.Identity, tree.Identity) {
		return false
	}
	path := tree.Path
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	return plan.Task == tree.Task && plan.Worktree == path
}

// sameJSON compares two values of one type, which can differ only in spacing.
func sameJSON(a, b json.RawMessage) bool {
	var one, two bytes.Buffer
	return json.Compact(&one, a) == nil && json.Compact(&two, b) == nil && bytes.Equal(one.Bytes(), two.Bytes())
}

// stopHalf runs the teardown half and says whether the clean half may start.
// Its outcomes are printed only in text mode; JSON carries them in the report.
// The error is that of the request itself, printed here too.
func stopHalf(dir string, plans []json.RawMessage, grace int, include, asJSON bool, stdout, stderr io.Writer) ([]teardownReport, bool, error) {
	reports, err := runTeardownPlans(dir, plans, grace, include)
	if err != nil {
		fail(stderr, err)
		return nil, false, err
	}
	ok := true
	for _, report := range reports {
		for _, outcome := range report.Outcomes {
			if !asJSON {
				fmt.Fprintf(stdout, "%s %s %s: %s\n", report.Task, outcome.Kind, outcome.ID, outcome.Result)
			}
			if strings.HasPrefix(outcome.Result, "failed") {
				ok = false
			}
		}
		if report.Error != "" {
			fmt.Fprintf(stderr, "herdsman: %s: %s\n", report.Task, report.Error)
			ok = false
		}
	}
	return reports, ok, nil
}

// writeDownJSON emits one document holding both halves. Its warnings are those of
// both, on stderr too, and a list even when empty. A failure is why a half
// that was asked for has no reports; the document has an error only then.
func writeDownJSON(stdout, stderr io.Writer, stopPlans []json.RawMessage, stopped []teardownReport, plans []json.RawMessage, warnings []string, rawReports []json.RawMessage, failure error, code int) int {
	if stopped == nil {
		stopped = []teardownReport{}
	}
	document := map[string]any{
		"teardown": map[string]any{"plans": orEmpty(stopPlans), "reports": stopped},
		"plans":    orEmpty(plans), "reports": orEmpty(rawReports), "warnings": append([]string{}, warnings...),
	}
	if failure != nil {
		document["error"] = failure.Error()
	}
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(document); err != nil {
		return fail(stderr, err)
	}
	return code
}

func runDown(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := verbFlags("down", stderr)
	options := addCleanFlags(fs)
	grace := fs.Int("grace", 0, "seconds between the polite and the forced stop")
	include := fs.String("include", "", `also stop what is only "associated"`)
	positional, _, err := parseVerb(fs, args)
	if err != nil {
		return 2
	}
	selector, err := options.selector(positional)
	if err != nil {
		return usageError(stderr, err.Error())
	}
	if *grace < 0 {
		return usageError(stderr, "--grace is a number of seconds")
	}
	if *include != "" && *include != "associated" {
		return usageError(stderr, `--include takes only "associated"`)
	}
	dir, err := workingFolder()
	if err != nil {
		return fail(stderr, err)
	}
	plans, rawPlans, warnings, err := callCleanPlan(cleanPlanRequest(dir, selector, options), stderr)
	if err != nil {
		return fail(stderr, err)
	}
	// An early end says what the list skips, too.
	printSkipped := func() {
		skipped := slices.DeleteFunc(slices.Clone(plans), func(plan cleanPlan) bool { return plan.Blocked == "" })
		if len(skipped) > 0 && options.bulk() && !*options.asJSON {
			printCleanPlans(stdout, skipped, true)
		}
	}
	chosen, stop := options.checkPlans(plans, true)
	if stop != "" {
		printSkipped()
		fmt.Fprintf(stderr, "herdsman: %s\n", stop)
		return 1
	}
	if len(chosen) == 0 {
		if *options.asJSON {
			return writeDownJSON(stdout, stderr, nil, nil, rawPlans, warnings, nil, nil, 0)
		}
		if len(plans) > 0 {
			printCleanPlans(stdout, plans, options.bulk())
		}
		fmt.Fprintln(stdout, "nothing to take down")
		return 0
	}
	planned, err := teardownPlansFor(dir, chosen)
	if err != nil {
		printSkipped()
		return fail(stderr, err)
	}
	for _, warning := range planned.Warnings {
		if slices.Contains(warnings, warning) {
			continue // The clean plan of the same tree said it already.
		}
		fmt.Fprintf(stderr, "herdsman: warning: %s\n", warning)
		warnings = append(warnings, warning)
	}
	stopping := planned.Plans
	if !*options.asJSON {
		printTeardownPlans(stdout, stopping)
		printCleanPlans(stdout, plans, options.bulk())
	}
	if ok, code := options.approve(stdin, stdout, stderr, "stop and free these? [y/N] "); !ok {
		return code
	}
	includeAssociated := *include == "associated"
	var stopped []teardownReport
	if planned.Hooks || hasStops(stopping, includeAssociated) {
		var ok bool
		var failure error
		if stopped, ok, failure = stopHalf(dir, stopping, *grace, includeAssociated, *options.asJSON, stdout, stderr); !ok {
			if *options.asJSON {
				return writeDownJSON(stdout, stderr, stopping, stopped, rawPlans, warnings, nil, failure, 1)
			}
			return 1
		}
	}
	reports, rawReports, err := callClean(dir, chosen, options)
	if err != nil {
		code := fail(stderr, err)
		if *options.asJSON {
			// What was stopped stays stopped, so the document still says it.
			return writeDownJSON(stdout, stderr, stopping, stopped, rawPlans, warnings, nil, err, code)
		}
		return code
	}
	if *options.asJSON {
		code := 0
		for _, report := range reports {
			if report.Error != "" {
				code = 1
			}
		}
		return writeDownJSON(stdout, stderr, stopping, stopped, rawPlans, warnings, rawReports, nil, code)
	}
	return printCleanReports(stdout, stderr, reports)
}
