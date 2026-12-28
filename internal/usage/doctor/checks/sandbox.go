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
	// Output runs a program and returns what it wrote, also with an error.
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
	for i, program := range s.Containers {
		if _, err := c.LookPath(program); err != nil {
			out = append(out, failed(s.edit("usage.sandbox_programs"), "entry %d of usage.sandbox_programs is a program that does not exist", i+1))
			continue
		}
		out = append(out, ok("the program of entry %d of usage.sandbox_programs is there", i+1))
	}
	if _, err := c.LookPath("sbx"); err != nil {
		return append(out, skipped("", "sbx is not installed, so it has no rule to look at"))
	}
	return append(out, c.rules(ctx, fmt.Sprintf("localhost:%d", s.Port))...)
}

// rules asks for each sandbox by its name, because one can have a rule that differs
// from the general one.
func (c SandboxCheck) rules(ctx context.Context, at string) []doctor.Finding {
	const list = "sbx ls"
	names, err := c.Output(ctx, "sbx", "ls", "--quiet")
	sandboxes := strings.Fields(names)
	switch {
	case err != nil || slices.ContainsFunc(sandboxes, notAName):
		return []doctor.Finding{skipped(list, "sbx did not list its sandboxes, so nobody knows whether one can reach %s", at)}
	case len(sandboxes) == 0:
		return []doctor.Finding{skipped(list, "sbx has no sandbox now; look again when one is there, because it needs a rule for %s", at)}
	}
	return beside(sandboxes, func(name string) doctor.Finding {
		switch c.allows(ctx, at, name) {
		case yes:
			return ok("sbx lets the sandbox %s reach %s", name, at)
		case no:
			return failed(doctor.Command("sbx", "policy", "allow", "network", "--sandbox", name, at),
				"sbx does not let the sandbox %s reach %s; when it has a rule against that, take that one out too", name, at)
		}
		return skipped(doctor.Command("sbx", "policy", "check", "network", "--sandbox", name, at), "sbx did not say plainly whether the sandbox %s can reach %s", name, at)
	})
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
// answer that is plain counts. A no can come with an exit code.
func (c SandboxCheck) allows(ctx context.Context, at, sandbox string) allowed {
	out, _ := c.Output(ctx, "sbx", "policy", "check", "network", "--json", "--sandbox", sandbox, at)
	var got struct {
		Allowed  *bool  `json:"allowed"`
		Decision string `json:"decision"`
	}
	if json.Unmarshal([]byte(out), &got) != nil {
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
