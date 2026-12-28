package checks

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// SandboxCheck looks whether the programs that run agents in a container are there,
// and whether Docker's sandbox lets the agents reach the receiver. It adds no rule.
type SandboxCheck struct {
	Facts
	LookPath func(name string) (string, error)
	// Output runs a program and returns what it wrote, also when its exit code is not 0.
	Output func(ctx context.Context, program string, args ...string) (string, error)
}

// Name implements doctor.Check.
func (SandboxCheck) Name() string { return "sandbox" }

// Look implements doctor.Check.
func (c SandboxCheck) Look(ctx context.Context) []doctor.Finding {
	s, skip := c.settings(ctx)
	switch {
	case skip != nil:
		return skip
	case len(s.Containers) == 0:
		return []doctor.Finding{skipped("", "usage.sandbox_programs names no program, so no agent runs in a container")}
	}
	var out []doctor.Finding
	for _, program := range s.Containers {
		if _, err := c.LookPath(program); err != nil {
			out = append(out, failed(s.without("usage.sandbox_programs", s.Containers, program), "usage.sandbox_programs names %s, which does not exist", program))
			continue
		}
		out = append(out, ok("%s is there", program))
	}
	if _, err := c.LookPath("sbx"); err != nil {
		return append(out, skipped("", "sbx is not installed, so it has no rule to look at"))
	}
	return append(out, c.rules(ctx, fmt.Sprintf("localhost:%d", s.Port))...)
}

// rules looks at the rule for all sandboxes first. Without it, a sandbox can have one
// of its own.
func (c SandboxCheck) rules(ctx context.Context, at string) []doctor.Finding {
	switch c.allows(ctx, at) {
	case yes:
		return []doctor.Finding{ok("sbx lets a sandbox reach %s", at)}
	case unclear:
		return []doctor.Finding{unread(at)}
	}
	names, err := c.Output(ctx, "sbx", "ls", "--quiet")
	sandboxes := strings.Fields(names)
	if err != nil || len(sandboxes) == 0 || slices.ContainsFunc(sandboxes, notAName) {
		return []doctor.Finding{failed(doctor.Command("sbx", "policy", "allow", "network", at), "sbx has no rule that lets a sandbox reach %s", at)}
	}
	return beside(sandboxes, func(name string) doctor.Finding {
		switch c.allows(ctx, at, "--sandbox", name) {
		case yes:
			return ok("sbx lets the sandbox %s reach %s", name, at)
		case unclear:
			return unread(at, "--sandbox", name)
		}
		return failed(doctor.Command("sbx", "policy", "allow", "network", "--sandbox", name, at), "sbx has no rule that lets the sandbox %s reach %s", name, at)
	})
}

func unread(at string, more ...string) doctor.Finding {
	return skipped(checkRule(at, more...), "sbx did not say plainly whether a sandbox can reach %s; the command shows its answer", at)
}

func checkRule(at string, more ...string) string {
	return doctor.Command(append(append([]string{"sbx", "policy", "check", "network"}, more...), at)...)
}

// notAName finds a word that is an option or a sentence, and no sandbox.
func notAName(word string) bool {
	return strings.HasPrefix(word, "-") || strings.ContainsFunc(word, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_.", r))
	})
}

type allowed int

const (
	unclear allowed = iota
	yes
	no
)

// allows asks sbx, which only looks. How it answers is not documented, so only an
// answer that is plain counts.
func (c SandboxCheck) allows(ctx context.Context, at string, more ...string) allowed {
	out, err := c.Output(ctx, "sbx", append(append([]string{"policy", "check", "network", "--json"}, more...), at)...)
	var got struct {
		Allowed  *bool  `json:"allowed"`
		Decision string `json:"decision"`
	}
	if err != nil || json.Unmarshal([]byte(out), &got) != nil {
		return unclear
	}
	word := strings.ToLower(got.Decision)
	switch {
	case got.Allowed != nil && *got.Allowed, word == "allow", word == "allowed":
		return yes
	case got.Allowed != nil, word == "deny", word == "denied":
		return no
	}
	return unclear
}
