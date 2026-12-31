package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
)

const cleanHelp = `usage: herdsman clean [<task>|--merged|--route <folder>|--all] [-y] [--force]
                      [--keep-branch] [--delete-branch] [--archive-only]
                      [--force-irreversible <path>]... [--json]

Frees what a task holds. A verified snapshot comes first, including ignored files;
every path must then be captured, rebuildable or named, or nothing is removed.
The branch is deleted only with proof that it was integrated; --delete-branch
also accepts a branch whose every commit is patch-identical on the default one.
--archive-only stops after the snapshot and removes nothing, so it alone lets
--force run with -y and no terminal. No snapshot holds the work in a submodule:
it names each one that has some.

exit codes:
  0  every selected tree was freed
  1  a tree was refused, or a step failed
  2  bad usage, or no terminal to ask on
`

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// treeIdentity is what a worktree is known by, in the service's own words. Two
// worktrees can have the same task, branch, path and head at different times,
// and never the same identity. It is handed back whole and never read here.
type treeIdentity = json.RawMessage

// cleanTree is one planned tree, as it is handed back to be freed.
type cleanTree struct {
	Task     string       `json:"task"`
	Branch   string       `json:"branch"`
	Path     string       `json:"path"`
	Head     string       `json:"head"`
	Identity treeIdentity `json:"identity,omitempty"`
}

type cleanPlan struct {
	cleanTree
	NeedsForce   bool     `json:"needs_force"`
	Reason       string   `json:"reason"`
	Blocked      string   `json:"blocked"`
	Running      []string `json:"running"`
	BranchAction string   `json:"branch_action"`
	PRHead       string   `json:"pull_request_head"`

	HasSubmodules     bool               `json:"has_submodules"`
	UnsavedSubmodules []unsavedSubmodule `json:"unsaved_submodules"`
}

// unsavedSubmodule is a submodule with work that a snapshot of its tree does not
// hold.
type unsavedSubmodule struct {
	Submodule string   `json:"submodule"`
	Work      []string `json:"work"`
}

// describeUnsaved names the submodules, each with the kinds of its work.
func describeUnsaved(unsaved []unsavedSubmodule) string {
	named := make([]string, 0, len(unsaved))
	for _, one := range unsaved {
		named = append(named, "the submodule "+one.Submodule+" ("+strings.Join(one.Work, "; ")+")")
	}
	return strings.Join(named, ", ")
}

type cleanReport struct {
	Task           string   `json:"task"`
	Snapshot       string   `json:"snapshot"`
	ArchiveOnly    bool     `json:"archive_only"`
	Lost           []string `json:"lost"`
	Submodules     []string `json:"submodules"`
	UnmatchedNames []string `json:"unmatched_names"`
	BranchDeleted  bool     `json:"branch_deleted"`
	BranchReason   string   `json:"branch_reason"`
	Kept           []string `json:"kept"`
	Warnings       []string `json:"warnings"`
	Error          string   `json:"error"`

	UnsavedSubmodules []unsavedSubmodule `json:"unsaved_submodules"`
}

// cleanOptions are the flags clean and down share.
type cleanOptions struct {
	yes, all, merged, force, keepBranch, deleteBranch, archiveOnly, asJSON *bool
	route                                                                  *string
	named                                                                  *stringList
}

func addCleanFlags(fs *flag.FlagSet) *cleanOptions {
	named := &stringList{}
	fs.Var(named, "force-irreversible", "lose this path or glob, which no snapshot holds")
	return &cleanOptions{
		yes: fs.Bool("y", false, "do not ask"), all: fs.Bool("all", false, "every task"),
		merged: fs.Bool("merged", false, "every integrated task"), force: fs.Bool("force", false, "go on with unsaved work, which the snapshot holds"),
		keepBranch: fs.Bool("keep-branch", false, "keep the branch"), asJSON: fs.Bool("json", false, "print every plan and report as JSON"),
		deleteBranch: fs.Bool("delete-branch", false, "also delete a branch whose changes are all on the default branch, patch for patch"),
		archiveOnly:  fs.Bool("archive-only", false, "take the snapshot and remove nothing"),
		route:        fs.String("route", "", "every task of a route folder"), named: named,
	}
}

// selector validates the choice of trees and returns the named task, if any.
func (o *cleanOptions) selector(positional []string) (string, error) {
	if *o.deleteBranch && (*o.keepBranch || *o.archiveOnly) {
		return "", fmt.Errorf("--delete-branch cannot go with --keep-branch or --archive-only")
	}
	chosen := len(positional)
	for _, set := range []bool{*o.route != "", *o.all, *o.merged} {
		if set {
			chosen++
		}
	}
	if chosen > 1 {
		return "", fmt.Errorf("name one task, or --merged, or --route, or --all")
	}
	if len(positional) == 1 {
		return positional[0], nil
	}
	return "", nil
}

func (o *cleanOptions) bulk() bool { return *o.route != "" || *o.all || *o.merged }

// callCleanPlan prints the warnings of the plans on stderr and hands them back,
// for a document to carry them too.
func callCleanPlan(request map[string]any, stderr io.Writer) ([]cleanPlan, []json.RawMessage, []string, error) {
	raw, err := callWorktree("CleanPlan", request)
	if err != nil {
		return nil, nil, nil, daemonAdvice().Unread(err)
	}
	var typed struct {
		Plans            []cleanPlan `json:"plans"`
		Warnings         []string    `json:"warnings"`
		FirstRebuildable []string    `json:"first_rebuildable"`
	}
	if err := json.Unmarshal(raw, &typed); err != nil {
		return nil, nil, nil, err
	}
	for _, warning := range typed.Warnings {
		fmt.Fprintf(stderr, "herdsman: warning: %s\n", warning)
	}
	if len(typed.FirstRebuildable) > 0 {
		fmt.Fprintf(stderr, "herdsman: a first clean here: these are treated as rebuildable and left out of the snapshot: %s; the snapshot section of herdsman.config.json changes them\n", strings.Join(typed.FirstRebuildable, ", "))
	}
	var plain struct {
		Plans []json.RawMessage `json:"plans"`
	}
	if err := json.Unmarshal(raw, &plain); err != nil {
		return nil, nil, nil, err
	}
	return typed.Plans, plain.Plans, typed.Warnings, nil
}

// printCleanPlans prints what a list leaves out with the way on. The refusal of a single
// task says the reason and the way on itself.
func printCleanPlans(w io.Writer, plans []cleanPlan, bulk bool) {
	table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "TASK\tBRANCH\tBRANCH ACTION\tNOTE")
	for _, plan := range plans {
		note := plan.Reason
		if plan.Blocked != "" {
			reason, _, _ := strings.Cut(plan.Blocked, "\n")
			if note = "skipped"; bulk {
				note += ": " + reason
			}
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", plan.Task, plan.Branch, plan.BranchAction, note)
	}
	table.Flush()
	for _, plan := range plans {
		if _, next, more := strings.Cut(plan.Blocked, "\n"); more && bulk {
			fmt.Fprintf(w, "%s: %s\n", plan.Task, next)
		}
	}
}

// checkPlans returns the plans to carry out or the message that stops them all.
func (o *cleanOptions) checkPlans(plans []cleanPlan, allowRunning bool) ([]cleanPlan, string) {
	chosen := make([]cleanPlan, 0, len(plans))
	for _, plan := range plans {
		switch {
		case plan.Blocked != "" && o.bulk():
			continue
		case plan.Blocked != "":
			return nil, fmt.Sprintf("%s: %s", plan.Task, plan.Blocked)
		case len(plan.Running) > 0 && !allowRunning:
			return nil, fmt.Sprintf("%s still runs %s; run herdsman teardown or herdsman down first", plan.Task, strings.Join(plan.Running, ", "))
		case plan.NeedsForce && !*o.force && !*o.archiveOnly && len(plan.UnsavedSubmodules) > 0:
			return nil, fmt.Sprintf("%s: %s; the snapshot does not hold what these have: %s; commit and push it there, then commit the submodules in the tree", plan.Task, plan.Reason, describeUnsaved(plan.UnsavedSubmodules))
		case plan.NeedsForce && !*o.force && !*o.archiveOnly && plan.HasSubmodules:
			return nil, fmt.Sprintf("%s: %s; --force goes on, but the snapshot saves only which commit each submodule is at", plan.Task, plan.Reason)
		case plan.NeedsForce && !*o.force && !*o.archiveOnly:
			return nil, fmt.Sprintf("%s: %s; --force goes on, because the snapshot holds it", plan.Task, plan.Reason)
		}
		chosen = append(chosen, plan)
	}
	return chosen, ""
}

// approve asks when it must. --force always asks, because losing a tree with
// unsaved work in it is not something a script should do unattended, unless
// --archive-only says that nothing will be removed.
func (o *cleanOptions) approve(stdin io.Reader, stdout, stderr io.Writer, question string) (bool, int) {
	if *o.asJSON {
		stdout = stderr // Standard output carries only the document.
	}
	if len(*o.named) > 0 {
		fmt.Fprintf(stdout, "what these match and no snapshot holds is lost for good: %s\n", strings.Join(*o.named, ", "))
	}
	if *o.yes && (!*o.force || *o.archiveOnly) {
		return true, 0
	}
	if !stdinIsTerminal(stdin) {
		if *o.force {
			return false, usageError(stderr, "--force needs a terminal to ask on")
		}
		return false, usageError(stderr, "no terminal to ask on: read this plan and pass -y")
	}
	ok, err := confirmQuestion(stdin, stdout, question)
	if err != nil {
		return false, fail(stderr, err)
	}
	if !ok {
		fmt.Fprintln(stdout, "nothing was removed")
	}
	return ok, 0
}

func printCleanReports(stdout, stderr io.Writer, reports []cleanReport) int {
	code := 0
	for _, report := range reports {
		if report.Error != "" {
			fmt.Fprintf(stderr, "herdsman: %s: %s\n", report.Task, report.Error)
			code = 1
			continue
		}
		if report.ArchiveOnly {
			fmt.Fprintf(stdout, "%s: archived as %s, nothing removed\n", report.Task, report.Snapshot)
			if len(report.UnsavedSubmodules) > 0 {
				fmt.Fprintf(stdout, "  not in the snapshot: %s; commit and push it there\n", describeUnsaved(report.UnsavedSubmodules))
			}
			for _, warning := range report.Warnings {
				fmt.Fprintf(stderr, "herdsman: %s: warning: %s\n", report.Task, warning)
			}
			continue
		}
		branch := "branch kept"
		if report.BranchDeleted {
			branch = "branch deleted (" + report.BranchReason + ")"
		}
		fmt.Fprintf(stdout, "%s: freed, %s\n", report.Task, branch)
		if len(report.Submodules) > 0 {
			fmt.Fprintf(stdout, "  submodules to fetch again after a restore: %s\n", strings.Join(report.Submodules, ", "))
		}
		if len(report.Lost) > 0 {
			fmt.Fprintf(stdout, "  lost for good: %s\n", strings.Join(report.Lost, ", "))
		}
		if len(report.UnmatchedNames) > 0 {
			fmt.Fprintf(stdout, "  matched nothing: %s\n", strings.Join(report.UnmatchedNames, ", "))
		}
		if len(report.Kept) > 0 {
			fmt.Fprintf(stdout, "  kept: %s\n", strings.Join(report.Kept, ", "))
		}
		for _, warning := range report.Warnings {
			fmt.Fprintf(stderr, "herdsman: %s: warning: %s\n", report.Task, warning)
		}
		if report.Snapshot != "" {
			fmt.Fprintf(stdout, "  restore with: herdsman undo %s\n", report.Snapshot)
		}
	}
	return code
}

// callClean hands back each tree as its plan saw it, because a name can be
// another tree's too. It also hands back each plan's pull request head, so that
// one pass reads GitHub once. The map is never nil: nil would ask the service to
// read again.
func callClean(dir string, plans []cleanPlan, o *cleanOptions) ([]cleanReport, []json.RawMessage, error) {
	heads := make(map[string]string, len(plans))
	tasks := make([]string, 0, len(plans))
	trees := make([]cleanTree, 0, len(plans))
	for _, plan := range plans {
		if plan.PRHead != "" {
			heads[plan.Branch] = plan.PRHead
		}
		tasks = append(tasks, plan.Task)
		trees = append(trees, plan.cleanTree)
	}
	raw, err := callWorktreeHooks("Clean", map[string]any{"dir": dir, "tasks": tasks, "trees": trees, "force": *o.force, "keep_branch": *o.keepBranch, "delete_branch": *o.deleteBranch, "archive_only": *o.archiveOnly, "named": []string(*o.named), "pull_request_heads": heads})
	if err != nil {
		return nil, nil, err
	}
	var typed struct {
		Reports []cleanReport `json:"reports"`
	}
	if err := json.Unmarshal(raw, &typed); err != nil {
		return nil, nil, err
	}
	var plain struct {
		Reports []json.RawMessage `json:"reports"`
	}
	if err := json.Unmarshal(raw, &plain); err != nil {
		return nil, nil, err
	}
	return typed.Reports, plain.Reports, nil
}

func cleanPlanRequest(dir, selector string, o *cleanOptions) map[string]any {
	return map[string]any{"dir": dir, "selector": selector, "route": *o.route, "all": *o.all, "merged": *o.merged, "keep_branch": *o.keepBranch, "delete_branch": *o.deleteBranch}
}

func init() {
	register(command{name: "clean", summary: "Free what a task holds, after a verified snapshot.", help: cleanHelp, run: runClean})
}

func runClean(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := verbFlags("clean", stderr)
	options := addCleanFlags(fs)
	positional, _, err := parseVerb(fs, args)
	if err != nil {
		return 2
	}
	selector, err := options.selector(positional)
	if err != nil {
		return usageError(stderr, err.Error())
	}
	dir, err := workingFolder()
	if err != nil {
		return fail(stderr, err)
	}
	plans, rawPlans, warnings, err := callCleanPlan(cleanPlanRequest(dir, selector, options), stderr)
	if err != nil {
		return fail(stderr, err)
	}
	if !*options.asJSON {
		printCleanPlans(stdout, plans, options.bulk())
	}
	chosen, stop := options.checkPlans(plans, false)
	if stop != "" {
		fmt.Fprintf(stderr, "herdsman: %s\n", stop)
		return 1
	}
	if len(chosen) == 0 {
		if *options.asJSON {
			return writeCleanJSON(stdout, stderr, rawPlans, warnings, nil, nil)
		}
		fmt.Fprintln(stdout, "nothing to clean")
		return 0
	}
	if ok, code := options.approve(stdin, stdout, stderr, "free these? [y/N] "); !ok {
		return code
	}
	reports, rawReports, err := callClean(dir, chosen, options)
	if err != nil {
		return fail(stderr, err)
	}
	if *options.asJSON {
		return writeCleanJSON(stdout, stderr, rawPlans, warnings, rawReports, reports)
	}
	return printCleanReports(stdout, stderr, reports)
}

func orEmpty(list []json.RawMessage) []json.RawMessage {
	if list == nil {
		return []json.RawMessage{}
	}
	return list
}

// writeCleanJSON emits one document. Its warnings are on stderr too, where a
// reader of the document does not see them; they are a list even when empty.
func writeCleanJSON(stdout, stderr io.Writer, plans []json.RawMessage, warnings []string, rawReports []json.RawMessage, reports []cleanReport) int {
	encoder := json.NewEncoder(stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(map[string]any{"plans": orEmpty(plans), "reports": orEmpty(rawReports), "warnings": append([]string{}, warnings...)}); err != nil {
		return fail(stderr, err)
	}
	for _, report := range reports {
		if report.Error != "" {
			return 1
		}
	}
	return 0
}
