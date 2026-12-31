package message

import (
	"os"
	"strings"
	"testing"
)

// The refusal names a process only when the lock names one in plain digits, and
// never says that the owner is dead.
func TestALockInTheWayOfAService(t *testing.T) {
	for _, tc := range []struct{ name, pid, want string }{
		{"a process", "4711\n", ", made by process 4711. "},
		{"no pid file", "", `courier.lock". `},
		{"zero", "0\n", `courier.lock". `},
		{"two lines", "4711\n4712\n", `courier.lock". `},
		{"a command", "1; true\n", `courier.lock". `},
		{"an escape", "\x1b[2J\n", `courier.lock". `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCase(t, true)
			if err := os.Mkdir(c.in("courier.lock"), 0o700); err != nil {
				t.Fatal(err)
			}
			if tc.pid != "" {
				c.write(c.in("courier.lock", "pid"), tc.pid)
			}
			out, code := c.courier()
			for _, want := range []string{"courier lock exists: ", c.in("courier.lock"), tc.want, "Either another courier runs for this inbox, or one has ended and left its lock.", "docs/left-locks.md"} {
				if !strings.Contains(out, want) {
					t.Errorf("%q is not in %q", want, out)
				}
			}
			if code != 2 || strings.Contains(out, "rm ") || strings.Count(strings.TrimSpace(out), "\n") != 0 {
				t.Errorf("exit %d: %q", code, out)
			}
			if _, err := os.Stat(c.in("courier.lock")); err != nil {
				t.Error("the refused courier took the lock away")
			}
		})
	}
}
