package watch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	again, _ := r.run("7 8", "state", 0)
	if n := strings.Count(out.String()+again, "PR 7 NEW head"); n != 1 {
		t.Errorf("the new head was printed %d times: %q, then %q", n, out.String(), again)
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
