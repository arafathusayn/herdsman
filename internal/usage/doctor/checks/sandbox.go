package checks

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

// SandboxCheck looks whether the programs that run agents in a container are there.
type SandboxCheck struct {
	Facts
	LookPath func(name string) (string, error)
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
		return []doctor.Finding{skipped("", "usage.sandbox_programs names no program")}
	}
	var out []doctor.Finding
	for i, program := range s.Containers {
		if _, err := c.LookPath(program); err != nil {
			where, next := s.entry("usage.sandbox_programs", i+1)
			out = append(out, failed(next, "there is no program of the name in %s", where))
		}
	}
	if len(out) == 0 {
		out = append(out, ok("the programs in usage.sandbox_programs are there; the sessions that they start in a container run, but they are not counted"))
	}
	return out
}
