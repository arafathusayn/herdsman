package watch

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"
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
