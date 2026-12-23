package watch

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"
)

func TestG15CanceledPRReadIsNotCounted(t *testing.T) {
	r := newPRRig(t)
	r.fixture("7-view.json", view("OPEN", "aaaa1111"))
	run := func(t *testing.T, ctx context.Context, env map[string]string, gh func(context.Context, []string, ...string) ([]byte, error)) (string, int) {
		t.Helper()
		var out bytes.Buffer
		now := time.Now()
		d := Deps{Stdout: &out, Stderr: &out, Gh: gh,
			Sleep: func(dd time.Duration) bool { now = now.Add(dd); return true }}
		code := PRs(ctx, func(k string) (string, bool) { v, ok := env[k]; return v, ok }, d)
		return out.String(), code
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = ctx
	env := map[string]string{"HERDSMAN_PRS": "7", "HERDSMAN_REPO": "org/repo", "HERDSMAN_PR_STATE": r.dir + "/s1",
		"HERDSMAN_PR_DEADLINE": "5", "HERDSMAN_PR_INTERVAL": "1"}
	out, code := run(t, ctx, env, func(c context.Context, _ []string, _ ...string) ([]byte, error) { return nil, c.Err() })
	if code != 0 || strings.Contains(out, "PR-WATCH-ERROR") || strings.Contains(out, "could not be read") {
		t.Fatalf("cancelled read: code=%d out=%q", code, out)
	}
	env["HERDSMAN_GH_ACCOUNT"] = "acct"
	out, code = run(t, ctx, env, func(c context.Context, _ []string, args ...string) ([]byte, error) { return nil, c.Err() })
	if code != 0 || strings.Contains(out, "PR-WATCH-ERROR") || strings.Contains(out, "no gh token") {
		t.Fatalf("cancelled token read: code=%d out=%q", code, out)
	}
}
