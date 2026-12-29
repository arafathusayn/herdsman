package watch

import (
	"context"
	"testing"
)

const webFlag = "watchdog web RSS 1001B>1000B"

// waitFlags is one pass of the waiter with the flags of the watchdog; nil is a
// waiter that reads none.
func (h *harness) waitFlags(read func() []string, extra ...string) string {
	h.t.Helper()
	out, code := h.run(func(ctx context.Context, env Env, d Deps) int {
		d.WatchdogFlags = read
		return Wait(ctx, env, d)
	}, append([]string{"DEADLINE", "0", "POLL", "1"}, extra...)...)
	if code != 0 {
		h.t.Fatalf("wait ended with %d", code)
	}
	return out
}

func (h *harness) reported() string {
	h.t.Helper()
	st, err := openState(h.env["HERDSMAN_STATE"])
	if err != nil {
		h.t.Fatal(err)
	}
	return st.read("watchdog-flags")
}

// A flag is reported once until it clears, also without a status check, and
// never as a flag of an agent.
func TestWaitReportsAWatchdogFlagOnce(t *testing.T) {
	for name, specs := range map[string]string{"without specs": "", "with specs": "im-a:w9:p1:"} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			var flags []string
			read := func() []string { return flags }
			step := func(want bool, now ...string) {
				t.Helper()
				flags = now
				out := h.waitFlags(read, "HERDSMAN_STATUS_SPECS", specs)
				check := noMatch
				if want {
					check = match
				}
				check(t, "flag", `^HEALTH `+webFlag+` \d{2}:\d{2}`, out)
			}
			step(true, webFlag)
			if got := h.reported(); got != webFlag {
				t.Fatalf("remembered %q", got)
			}
			step(false, webFlag)
			step(false)
			step(true, webFlag)
		})
	}
}

// With the watchdog off nothing is read, and nothing is written to the state.
func TestWaitWithoutWatchdogKeepsNoState(t *testing.T) {
	h := newHarness(t)
	h.waitFlags(nil)
	if got := h.reported(); got != "" {
		t.Fatalf("state watchdog-flags = %q", got)
	}
}
