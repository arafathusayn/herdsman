package checks

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// tool is the program of a service. Its numbers are known to be read right from the
// tested version on.
type tool struct {
	service, program, tested string
	install                  string // empty when no one command does it
	update                   string
	loses                    string // without lineTools
}

var allTools = []tool{
	{"claude", "claude", "2.1.358", "npm install -g @anthropic-ai/claude-code", "claude update", "Claude Code cannot say how much of a limit is used"},
	{"codex", "codex", "0.180.0", "npm install -g @openai/codex", "codex update", ""},
	{"antigravity", "agy", "1.6.4", "", "agy update", "Antigravity sends no numbers"},
}

// lineTools are what the status lines of Claude Code and Antigravity need to send
// their numbers.
var lineTools = []string{"jq", "curl"}

// ToolsCheck looks whether the programs of the reported services are there, and new
// enough.
type ToolsCheck struct {
	Facts
	LookPath func(name string) (string, error)
	// Version returns what a program says to --version.
	Version  func(ctx context.Context, program string) (string, error)
	Packages Packages
}

// Name implements doctor.Check.
func (ToolsCheck) Name() string { return "tools" }

// Look implements doctor.Check.
func (c ToolsCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	if skip != nil {
		return skip
	}
	reported := func(t tool) bool {
		return slices.ContainsFunc(s.Orgs, func(o Org) bool { return slices.Contains(o.Services, t.service) })
	}
	there := func(program string) bool { _, err := c.LookPath(program); return err == nil }
	used := slices.DeleteFunc(slices.Clone(allTools), func(t tool) bool { return !reported(t) })
	found := slices.DeleteFunc(slices.Clone(used), func(t tool) bool { return !there(t.program) })
	switch {
	case len(used) == 0:
		return []doctor.Finding{skipped(s.edit(s.Orgs[0].key("services")), "no service is reported")}
	case len(found) == 0:
		next := used[0].install
		if next == "" {
			next = s.edit(s.Orgs[0].key("services"))
		}
		return []doctor.Finding{failed(next, "none of the tools in usage.orgs.<name>.services is installed, so nothing can be reported")}
	}
	out := beside(used, func(t tool) doctor.Finding {
		if !there(t.program) {
			return skipped("", "%s is not installed, so nothing is reported about it", t.program)
		}
		return c.look(ctx, t)
	})
	var without []string
	for _, t := range found {
		if t.loses != "" {
			without = append(without, t.loses)
		}
	}
	if len(without) > 0 {
		for _, name := range lineTools {
			if !there(name) {
				out = append(out, failed(c.Packages.Install(name), "%s is missing, and without it %s", name, strings.Join(without, ", and ")))
				continue
			}
			out = append(out, ok("%s is there", name))
		}
	}
	return out
}

func (c ToolsCheck) look(ctx context.Context, t tool) doctor.Finding {
	text, err := c.Version(ctx, t.program)
	have := version.FindString(text)
	switch {
	case err != nil || have == "":
		return skipped(doctor.Command(t.program, "--version"), "%s did not say its version", t.program)
	case older(have, t.tested):
		return failed(t.update, "%s %s is older than %s, the version that was tested", t.program, have, t.tested)
	}
	return ok("%s %s", t.program, have)
}

var version = regexp.MustCompile(`\d+\.\d+\.\d+`)

// older compares two versions that have three numbers.
func older(a, b string) bool {
	numbers := func(text string) (out []int) {
		for part := range strings.SplitSeq(text, ".") {
			n, _ := strconv.Atoi(part)
			out = append(out, n)
		}
		return out
	}
	return slices.Compare(numbers(a), numbers(b)) < 0
}
