package watch

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

// What fails because the caller stopped the watcher is no event. A read that
// fails for any other reason is counted as before.
func TestAStoppedPRReadIsNoEvent(t *testing.T) {
	r := newPRRig(t)
	r.fixture("7-view.json", view("OPEN", "aaaa1111"))
	run := func(cause error, account string) (string, int) {
		t.Helper()
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		env := map[string]string{"HERDSMAN_PRS": "7", "HERDSMAN_REPO": "org/repo", "HERDSMAN_PR_STATE": t.TempDir(),
			"HERDSMAN_PR_DEADLINE": "5", "HERDSMAN_PR_INTERVAL": "1", "HERDSMAN_GH_ACCOUNT": account}
		now := time.Now()
		var out bytes.Buffer
		code := PRs(ctx, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, Deps{
			Stdout: &out, Stderr: &out, Now: func() time.Time { return now },
			Sleep: func(d time.Duration) bool { now = now.Add(d); return true },
			Gh: func(context.Context, []string, ...string) ([]byte, error) {
				if cause != nil {
					cancel(cause)
				}
				return nil, errors.New("gh failed")
			}})
		return out.String(), code
	}
	for _, account := range []string{"", "acct"} {
		if out, code := run(ErrStopped, account); code != 0 || out != "" {
			t.Errorf("account %q, stopped: code %d, output %q", account, code, out)
		}
		if out, _ := run(nil, account); !strings.Contains(out, "PR-WATCH-ERROR") {
			t.Errorf("account %q, a failed read: output %q", account, out)
		}
	}
}

// A stop while a later pull request is read keeps the event of an earlier one,
// whose snapshot is saved already.
func TestAStopKeepsTheEventsBeforeIt(t *testing.T) {
	r := newPRRig(t)
	r.fixture("7-view.json", view("OPEN", "aaaa1111"))
	r.fixture("8-view.json", view("OPEN", "cccc3333"))
	if out, code := r.run("7 8", "state", 0); code != 0 || strings.Contains(out, "NEW") {
		t.Fatalf("the baseline: %d, %q", code, out)
	}
	file := func(name string) string { return filepath.Join(r.dir, "state", name) }
	r.touch("8-viewfail")
	if out, code := r.run("8", "state", 0); code != 0 {
		t.Fatalf("one failed read: %d, %q", code, out)
	}
	r.remove("8-viewfail")
	kept := map[string]string{}
	for _, name := range []string{"pr-8.txt", "fail-8"} {
		b, err := os.ReadFile(file(name))
		if err != nil {
			t.Fatal(err)
		}
		kept[name] = string(b)
	}
	r.fixture("7-view.json", view("OPEN", "bbbb2222"))

	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	env := map[string]string{"HERDSMAN_PRS": "7 8", "HERDSMAN_REPO": "org/repo", "HERDSMAN_PR_STATE": filepath.Join(r.dir, "state"),
		"HERDSMAN_PR_DEADLINE": "0", "HERDSMAN_PR_INTERVAL": "1"}
	var out bytes.Buffer
	r.gh.err = &out
	code := PRs(ctx, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, Deps{Stdout: &out, Stderr: &out,
		Sleep: func(time.Duration) bool { t.Error("slept after the stop"); return false },
		Gh: func(ctx context.Context, env []string, args ...string) ([]byte, error) {
			if args[0] == "pr" && args[2] == "8" {
				cancel(ErrStopped)
				return nil, ctx.Err()
			}
			return r.gh.run(ctx, env, args...)
		}})
	if code != 0 || strings.Contains(out.String(), "TICK") || strings.Contains(out.String(), "ERROR") {
		t.Errorf("the stop: %d, %q", code, out.String())
	}
	for name, want := range kept {
		if b, err := os.ReadFile(file(name)); err != nil || string(b) != want {
			t.Errorf("%s = %q, %v; want %q", name, b, err, want)
		}
	}
	if _, err := os.Stat(file("next-8.txt")); !os.IsNotExist(err) {
		t.Errorf("the half read snapshot is there: %v", err)
	}
	const head = "PR 7 NEW head"
	if n := strings.Count(out.String(), head); n != 1 {
		t.Errorf("the stopped run printed the new head %d times: %q", n, out.String())
	}
	if again, _ := r.run("7 8", "state", 0); strings.Contains(again, head) {
		t.Errorf("the run after it printed the new head again: %q", again)
	}
}

// readAgents is a herdr-core whose screen is read, and one that is stopped
// while it is read.
type readAgents struct{ read func() (string, bool) }

func (a readAgents) Status(context.Context, string) (herdr.Status, bool) { return "", false }
func (a readAgents) Read(context.Context, string, int) (string, bool)    { return a.read() }

func TestAStoppedPaneReadIsNoEmptyScreen(t *testing.T) {
	for name, watcher := range map[string]func(context.Context, Env, Deps) int{"im-a": Implementers, "rv-1": Reviewer} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			env := map[string]string{"HERDSMAN_IMPLEMENTERS": "im-a", "HERDSMAN_EXEC_im_a": "1", "HERDSMAN_REVIEWER_PANE": "exec:1",
				"HERDSMAN_REPORTS": t.TempDir(), "HERDSMAN_STATE": state}
			run := func(ctx context.Context, read func() (string, bool)) string {
				t.Helper()
				var out bytes.Buffer
				if code := watcher(ctx, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, Deps{Stdout: &out, Stderr: &out,
					Agents: readAgents{read}, Sleep: func(time.Duration) bool { return false }}); code != 0 {
					t.Fatalf("exit %d, %q", code, out.String())
				}
				return out.String()
			}
			working := func() (string, bool) { return "Pursuing goal", true }
			run(context.Background(), working)
			before, err := os.ReadFile(filepath.Join(state, "hash-"+name))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			if out := run(ctx, func() (string, bool) { cancel(ErrStopped); return "", false }); out != "" {
				t.Errorf("a stopped read gave %q", out)
			}
			if after, _ := os.ReadFile(filepath.Join(state, "hash-"+name)); !bytes.Equal(before, after) {
				t.Errorf("the screen was saved as %q, before %q", after, before)
			}
		})
	}
}

// stoppedAgents are herdr-core agents whose watcher is stopped in the middle
// of one call, named "<agent> screen" or "<agent> status". That call and all
// after it give nothing.
type stoppedAgents struct {
	screen map[string]string
	status map[string]herdr.Status
	stopAt string
	stop   context.CancelCauseFunc
}

func (a *stoppedAgents) reads(ctx context.Context, call string) bool {
	if a.stopAt == call {
		a.stop(ErrStopped)
	}
	return ctx.Err() == nil
}

func (a *stoppedAgents) Status(ctx context.Context, id string) (herdr.Status, bool) {
	if !a.reads(ctx, id+" status") {
		return "", false
	}
	return a.status[id], true
}

func (a *stoppedAgents) Read(ctx context.Context, id string, lines int) (string, bool) {
	if !a.reads(ctx, id+" screen") {
		return "", false
	}
	all := strings.Split(strings.TrimSuffix(a.screen[id], "\n"), "\n")
	return strings.Join(all[max(0, len(all)-lines):], "\n") + "\n", true
}

// waitRig runs `herdsman wait` for the implementer im-a and the reviewer rv-1.
type waitRig struct {
	t      *testing.T
	env    map[string]string
	agents *stoppedAgents
	checks int // health checks that ran
}

func newWaitRig(t *testing.T) *waitRig {
	return &waitRig{t: t, env: map[string]string{"HERDSMAN_IMPLEMENTERS": "im-a", "HERDSMAN_EXEC_im_a": "im-a", "HERDSMAN_REVIEWERS": "rv-1:exec:rv-1",
		"HERDSMAN_REPORTS": t.TempDir(), "HERDSMAN_STATE": t.TempDir(), "DEADLINE": "0", "POLL": "60"},
		agents: &stoppedAgents{screen: map[string]string{}, status: map[string]herdr.Status{}}}
}

// wait is one run, stopped in the call stopAt ("" for none). An event ends its
// first sleep when onEvent is set, which that function can prepare.
func (r *waitRig) wait(stopAt string, onEvent func()) string {
	r.t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	r.agents.stop, r.agents.stopAt = cancel, stopAt
	if onEvent != nil {
		r.agents.stopAt = ""
	}
	now := time.Now()
	event := new(atomic.Bool)
	var out bytes.Buffer
	code := Wait(ctx, func(k string) (string, bool) { v, ok := r.env[k]; return v, ok }, Deps{Stdout: &out, Stderr: &out, Agents: r.agents,
		Now: func() time.Time { return now }, event: event,
		Sleep: func(time.Duration) bool {
			if ctx.Err() != nil || onEvent == nil {
				return false
			}
			onEvent()
			onEvent, r.agents.stopAt = nil, stopAt
			event.Store(true)
			return true
		},
		Status: func(context.Context, io.Writer, string) { r.checks++ }})
	if code != 0 {
		r.t.Fatalf("exit %d, %q", code, out.String())
	}
	return out.String()
}

// saved is what the waiter keeps about the screen of an agent.
func (r *waitRig) saved(name string) map[string]string {
	r.t.Helper()
	kept := map[string]string{}
	for _, key := range []string{"hash-", "blocked-", "stall-", "goaldone-"} {
		b, err := os.ReadFile(filepath.Join(r.env["HERDSMAN_STATE"], key+name))
		if err == nil {
			kept[key] = string(b)
		} else if !errors.Is(err, os.ErrNotExist) {
			r.t.Fatal(err)
		}
	}
	return kept
}

var waitReads = []struct{ agent, call string }{{"im-a", "screen"}, {"im-a", "status"}, {"rv-1", "screen"}, {"rv-1", "status"}}

// A stop in the middle of a read of the waiter leaves what is saved about that
// agent. The event before it, which is saved already, is printed once.
func TestAStoppedReadOfTheWaiterIsNoEmptyScreen(t *testing.T) {
	for _, at := range waitReads {
		for name, agent := range map[string]struct {
			screen string
			status herdr.Status
		}{"blocked": {"quiet", "blocked"}, "working": {"Pursuing goal", "working"}} {
			t.Run(at.agent+" "+at.call+" "+name, func(t *testing.T) {
				r := newWaitRig(t)
				r.agents.screen[at.agent], r.agents.status[at.agent] = agent.screen, agent.status
				r.wait("", nil)
				before := r.saved(at.agent)
				if before["hash-"] == "" {
					t.Fatalf("nothing is saved: %q", before)
				}
				if out := r.wait(at.agent+" "+at.call, nil); out != "" {
					t.Errorf("a stop without an event printed %q", out)
				}
				if after := r.saved(at.agent); !maps.Equal(before, after) {
					t.Errorf("a stop without an event saved %q, before %q", after, before)
				}

				if err := os.WriteFile(filepath.Join(r.env["HERDSMAN_REPORTS"], "a.md"), []byte("done"), 0o600); err != nil {
					t.Fatal(err)
				}
				out := r.wait(at.agent+" "+at.call, nil)
				if strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "REPORT a ") {
					t.Errorf("the stopped run printed %q, want only the report", out)
				}
				if after := r.saved(at.agent); !maps.Equal(before, after) {
					t.Errorf("the stop saved %q, before %q", after, before)
				}
				if again := r.wait("", nil); strings.Contains(again, "REPORT") || strings.Contains(again, "BLOCKED") {
					t.Errorf("the run after the stop printed %q", again)
				}
			})
		}
	}
}

// The same while the waiter looks again because of an event from Herdr.
func TestAStopWhileAnEventIsLookedAtIsNoEmptyScreen(t *testing.T) {
	for _, at := range waitReads {
		t.Run(at.agent+" "+at.call, func(t *testing.T) {
			r := newWaitRig(t)
			r.agents.screen["im-a"], r.agents.screen["rv-1"] = "quiet", "quiet"
			r.agents.status[at.agent] = "blocked"
			r.wait("", nil)
			before := r.saved(at.agent)
			if _, ok := before["blocked-"]; !ok {
				t.Fatalf("the block is not saved: %q", before)
			}
			r.env["DEADLINE"] = "600"
			out := r.wait(at.agent+" "+at.call, func() { r.agents.status["im-a"] = "blocked" })
			if at.agent == "im-a" { // the first one that is read, so there is no event before the stop
				if out != "" {
					t.Errorf("the stopped run printed %q", out)
				}
			} else if strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "BLOCKED im-a ") {
				t.Errorf("the stopped run printed %q, want only the block of im-a", out)
			}
			if after := r.saved(at.agent); !maps.Equal(before, after) {
				t.Errorf("the stop saved %q, before %q", after, before)
			}
			r.env["DEADLINE"] = "0"
			if again := r.wait("", nil); strings.Contains(again, "BLOCKED") {
				t.Errorf("the run after the stop printed %q", again)
			}
		})
	}
}

// A stopped waiter does not start the health check, which would put off the
// next one.
func TestAStoppedWaiterLeavesTheHealthCheckDue(t *testing.T) {
	for _, at := range waitReads {
		t.Run(at.agent+" "+at.call, func(t *testing.T) {
			r := newWaitRig(t)
			r.env["HERDSMAN_STATUS_SPECS"] = "im-a"
			if err := os.WriteFile(filepath.Join(r.env["HERDSMAN_STATE"], "health-at"), []byte("1\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			r.wait(at.agent+" "+at.call, nil)
			if r.checks != 0 {
				t.Error("the health check ran after the stop")
			}
			r.wait("", nil)
			if r.checks != 1 {
				t.Errorf("the next run made %d health checks, want 1", r.checks)
			}
		})
	}
}
