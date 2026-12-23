package route_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/policy"
	"github.com/arafathusayn/herdsman/internal/route"
)

var restrictedProfile = policy.Policy{Profile: policy.ProfileRestricted}

// confinedCore asks for one coordinator the restricted profile can confine. Its
// harness answers the version and the sandbox check the wrapper asks for.
func confinedCore(r *coreRig) route.UpRequest {
	r.t.Helper()
	codex := filepath.Join(r.t.TempDir(), "codex")
	script := `#!/bin/sh
if [ "$1" = --version ]; then echo 'codex-cli 0.164.0'; exit; fi
for a in "$@"; do case "$a" in default_permissions=*) name=${a#default_permissions=};; esac; done
cat <<RESULT
{"schemaVersion":1,"codexVersion":"0.164.0","checks":{"sandbox.filesystem_paths":{"status":"ok","details":{"permission profile":$name}},"network.env":{"details":{"managed proxy":"configured"}},"sandbox.helpers":{"details":{"filesystem sandbox":"restricted"}}}}
RESULT
`
	if err := os.WriteFile(codex, []byte(script), 0o700); err != nil {
		r.t.Fatal(err)
	}
	q := r.request()
	q.NoAdjutant, q.AdjutantCommand, q.OrchestratorCommand = true, "", codex+" --no-daemon"
	q.Policy, q.PairManual = restrictedProfile, true
	q.Core.NoticeSocket = "/srv/worker.sock"
	return q
}

// afterStep runs do once, when the first step of effect is done.
func afterStep(r *coreRig, spec ops.Spec, effect string, do func()) {
	for i, s := range spec.Steps {
		if s.Effect == effect {
			r.onFault = func(point string) {
				if point == fmt.Sprintf("step:%d:done", i) {
					r.onFault = nil
					do()
				}
			}
			return
		}
	}
	r.t.Fatalf("no %s step", effect)
}

// harnessesRun is how many of the route's launches got as far as a harness.
func harnessesRun(r *coreRig) int {
	r.t.Helper()
	execs, err := r.w.Records.List(context.Background(), r.repo, "harbor")
	if err != nil {
		r.t.Fatal(err)
	}
	n := 0
	for _, x := range execs {
		if len(r.w.Execed(x.LaunchIntent)) > 0 {
			n++
		}
	}
	return n
}

// resumeOf plans the resume of a start as if the route had run and stopped.
func resumeOf(t *testing.T, op *ops.Operation) ops.Spec {
	t.Helper()
	start := *op
	start.State = ops.OpDone
	plan, err := route.PlanControl(context.Background(), route.ControlRequest{Verb: route.VerbResume, Start: &start, Generation: 2, From: route.ControlStopped, Date: "2026-11-13"})
	if err != nil {
		t.Fatal(err)
	}
	return plan.Spec
}

// The register step lets the wrapper in the new terminal run its prelude and
// its harness, so the repository's policy of that moment decides it.
func TestRegisteringACoreLaunchIsHeldToThePolicyOfThatMoment(t *testing.T) {
	for name, tc := range map[string]struct {
		governing policy.Policy
		err       error
		want      string
	}{
		"restricted": {restrictedProfile, nil, "no sandbox"},
		"unreadable": {policy.Policy{}, errors.New("broken"), "cannot be read"},
	} {
		for _, resume := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s resume=%v", name, resume), func(t *testing.T) {
				r := newCoreRig(t)
				r.w.OpenApp()
				var governing policy.Policy
				var unreadable error
				r.policy = func(string) (policy.Policy, error) { return governing, unreadable }
				e, done := r.engine()
				defer done()
				q := r.request()
				q.NoAdjutant = true
				spec := r.plan(q).Spec
				before := 0
				if resume {
					spec = resumeOf(t, drive(t, e, spec))
					before = harnessesRun(r)
				}
				afterStep(r, spec, "core.spawn", func() { governing, unreadable = tc.governing, tc.err })
				op := drive(t, e, spec)
				if op.State != ops.OpFailed || !strings.Contains(lastError(op), tc.want) {
					t.Errorf("state %s: %s", op.State, lastError(op))
				}
				if n := harnessesRun(r); n != before {
					t.Errorf("%d harnesses ran, want %d", n, before)
				}
			})
		}
	}
}

func TestARestrictedCoreLaunchRegistersInItsOwnClone(t *testing.T) {
	r := newCoreRig(t)
	realRepo(t, r.rig)
	r.w.OpenApp()
	r.policy = func(string) (policy.Policy, error) { return restrictedProfile, nil }
	e, done := r.engine()
	defer done()
	op := drive(t, e, r.plan(confinedCore(r)).Spec)
	if n := harnessesRun(r); n != 1 || op.State != ops.OpStopped {
		t.Fatalf("start: %d harnesses, %s: %s", n, op.State, lastError(op))
	}
	op = drive(t, e, resumeOf(t, op))
	if n := harnessesRun(r); n != 2 || op.State != ops.OpStopped {
		t.Fatalf("resume: %d harnesses, %s: %s", n, op.State, lastError(op))
	}
}
