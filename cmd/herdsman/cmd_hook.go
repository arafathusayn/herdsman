package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/arafathusayn/herdsman/internal/approvals"
)

const hookHelp = `usage: herdsman hook <type> [--dry-run] [--approve] [--from <task>] [--json]
       herdsman hook show [<type>]

Runs one hook point for the current worktree, or for --from's. --dry-run prints
the expanded commands, and show lists what is configured. --approve shows the
templates that are not approved yet and accepts exactly these after a typed yes.
Only a person at a terminal approves: standard input and output must both be
one.

The type setup is the configured install command, or the one that the project's
lock file suggests, such as npm ci. Its --approve also accepts
worktree.path, setup.env and setup.share of a configuration file inside the
repository, which count for new worktrees only after that. With show, --approve
accepts all of this at once.

exit codes:
  0  done
  1  the hook failed or is not approved, or the answer was not yes
  2  bad usage, or an approval without a terminal
`

func init() {
	register(command{name: "hook", summary: "Show, approve or run a worktree hook.", help: hookHelp, run: runHook})
}

// approvalTerminal is where an approval is asked, and whether both ends are
// really a terminal. The question goes past the redaction of secrets, which
// could hide a part of what is approved. Tests replace it.
var approvalTerminal = func(stdin io.Reader, stdout io.Writer) (io.Writer, bool) {
	_, out, ok := defaultFormTerminals(stdin, stdout)
	return out, ok
}

// hookResult is the service's answer, as far as this command reads it.
type hookResult struct {
	Commands []struct {
		Hook     string `json:"hook"`
		Name     string `json:"name"`
		Template string `json:"template"`
		Rendered string `json:"rendered"`
		Approved bool   `json:"approved"`
	} `json:"commands"`
	Settings []struct {
		Key      string `json:"key"`
		Value    string `json:"value"`
		Template string `json:"template"`
		Approved bool   `json:"approved"`
	} `json:"settings"`
	Approved []string `json:"approved"`
	Project  string   `json:"project"`
}

func runHook(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := verbFlags("hook", stderr)
	dryRun := fs.Bool("dry-run", false, "print the commands without running them")
	approve := fs.Bool("approve", false, "ask to accept these templates; needs a terminal")
	from := fs.String("from", "", "use this task's worktree")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	positional, _, err := parseVerb(fs, args)
	if err != nil {
		return 2
	}
	kind := ""
	switch {
	case len(positional) == 1 && positional[0] == "show":
		*dryRun = true
	case len(positional) == 2 && positional[0] == "show":
		kind, *dryRun = positional[1], true
	case len(positional) == 1:
		kind = positional[0]
	default:
		return usageError(stderr, "hook takes one hook name, or show")
	}
	dir, err := workingFolder()
	if err != nil {
		return fail(stderr, err)
	}
	request := map[string]any{"dir": dir, "type": kind, "from": *from, "dry_run": *dryRun || *approve}
	data, result, err := callHook(request)
	if err != nil {
		return fail(stderr, err)
	}
	if question, texts := result.question(); *approve && len(texts) > 0 {
		out, attended := approvalTerminal(stdin, stdout)
		if !attended {
			return usageError(stderr, fmt.Sprintf("nothing was approved, because only a person at a terminal approves and standard input and output are not both one; run `herdsman hook %s --approve` in a terminal, inside %s, and see what it approves with --dry-run", strings.Join(positional, " "), result.Project))
		}
		ok, err := approvals.Ask(stdin, out, question)
		if err != nil {
			return fail(stderr, err)
		}
		if !ok {
			fmt.Fprintln(stderr, "herdsman: nothing was approved")
			return 1
		}
		request["approve"], request["accepted"] = true, texts
		if data, result, err = callHook(request); err != nil {
			return fail(stderr, err)
		}
	}
	if *asJSON {
		fmt.Fprintln(stdout, string(data))
		return 0
	}
	state := func(approved bool) string {
		if approved {
			return "approved"
		}
		return "needs approval"
	}
	for _, command := range result.Commands {
		fmt.Fprintf(stdout, "%s %s (%s): %s\n", command.Hook, command.Name, state(command.Approved), command.Rendered)
	}
	for _, setting := range result.Settings {
		fmt.Fprintf(stdout, "%s (%s): %s\n", setting.Key, state(setting.Approved), approvals.Shown(setting.Value))
	}
	for _, template := range result.Approved {
		fmt.Fprintf(stdout, "approved: %s\n", template)
	}
	return 0
}

func callHook(request map[string]any) ([]byte, hookResult, error) {
	var result hookResult
	data, err := callWorktreeHooks("Hook", request)
	if err != nil {
		return nil, result, err
	}
	return data, result, json.Unmarshal(data, &result)
}

// question is what an approval would accept, as the person reads it, and the
// exact texts. Without any there is nothing to ask.
func (r hookResult) question() (string, []string) {
	var question strings.Builder
	var texts []string
	fmt.Fprintf(&question, "Once approved, herdsman uses these for %s without another question:\n", approvals.Shown(r.Project))
	for _, command := range r.Commands {
		if !command.Approved {
			fmt.Fprintf(&question, "  %s %s: %s\n", command.Hook, approvals.Shown(command.Name), approvals.Shown(command.Template))
			texts = append(texts, command.Template)
		}
	}
	for _, setting := range r.Settings {
		if !setting.Approved {
			fmt.Fprintf(&question, "  %s = %s\n", setting.Key, approvals.Shown(setting.Value))
			texts = append(texts, setting.Template)
		}
	}
	return question.String(), texts
}
