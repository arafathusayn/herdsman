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
}

var allTools = []tool{
	{"claude", "claude", "2.1.358", "npm install -g @anthropic-ai/claude-code", "claude update"},
	{"codex", "codex", "0.180.0", "npm install -g @openai/codex", "codex update"},
	{"antigravity", "agy", "1.6.4", "", "agy update"},
}

// lineTools are what the status line of Claude Code needs to send its numbers.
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
	reported := func(service string) bool {
		return slices.ContainsFunc(s.Orgs, func(o Org) bool { return slices.Contains(o.Services, service) })
	}
	used := slices.DeleteFunc(slices.Clone(allTools), func(t tool) bool { return !reported(t.service) })
	out := beside(used, func(t tool) doctor.Finding { return c.look(ctx, s, t) })
	if reported("claude") {
		for _, name := range lineTools {
			if _, err := c.LookPath(name); err != nil {
				out = append(out, failed(c.Packages.Install(name), "%s is missing, and without it Claude Code cannot say how much of a limit is used", name))
				continue
			}
			out = append(out, ok("%s is there", name))
		}
	}
	if len(out) == 0 {
		out = append(out, skipped(setUp, "no service is reported"))
	}
	return out
}

func (c ToolsCheck) look(ctx context.Context, s Settings, t tool) doctor.Finding {
	if _, err := c.LookPath(t.program); err != nil {
		if t.install == "" {
			return failed(s.withoutService(t.service), "%s is missing; install it, or stop reports about it with the command", t.program)
		}
		return failed(t.install, "%s is missing; when you do not use it, take %s out of services in the settings instead", t.program, t.service)
	}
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

// withoutService is the command that takes a service from the first organisation that
// has it. The next look finds the next one.
func (s Settings) withoutService(service string) string {
	for _, o := range s.Orgs {
		if slices.Contains(o.Services, service) && len(o.Services) > 1 {
			return s.without("usage.orgs."+o.Name+".services", o.Services, service)
		}
	}
	return edit(s.Path)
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
