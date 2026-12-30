package daemon

import (
	"errors"
	"strings"
	"testing"
)

// recordInLock changes what the account lock says about the daemon that holds it.
func recordInLock(t *testing.T, h *harness, edit func(*AccountLock)) {
	t.Helper()
	l, ok := ReadAccountLock(h.home)
	if !ok {
		t.Fatal("the account lock has no record")
	}
	edit(&l)
	writeLock(t, h.home, l)
}

// A service that is started beside a daemon which somebody started by hand cannot take the
// account lock, and its manager tries again and again. So start changes nothing then, and
// names a next step that works.
func TestStartLeavesTheServiceAloneBesideAnotherDaemon(t *testing.T) {
	const stop, status = "stop it with herdsman daemon stop, or use it", "herdsman daemon status"
	for name, k := range map[string]struct {
		edit func(*AccountLock)
		says []string
		not  string
	}{
		"of this version":    {func(*AccountLock) {}, []string{"another daemon runs for this user", stop}, "the service is unchanged"},
		"of another version": {func(l *AccountLock) { l.Version = "0.0.1" }, []string{"version 0.0.1", stop}, "the service is unchanged"},
		"whose record names nobody": {func(l *AccountLock) { *l = AccountLock{} },
			[]string{"a daemon holds ", ".herdsman-daemon.lock", "its record does not say which one", "the service is unchanged", status}, "daemon stop"},
		"of another folder": {func(l *AccountLock) { l.PrivateHome, l.Socket = "/other/a b", "/other/a b/run/daemon.sock" },
			[]string{"another daemon runs for this user", "the service is unchanged", "herdsman daemon --private-home '/other/a b' status"}, "daemon stop"},
	} {
		for _, installed := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", installed", false: ", not installed"}[installed], func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					c.start() // By hand: the service manager does not run it.
					if installed {
						writeUnit(t, c.s, "the service")
					}
					recordInLock(t, c.harness, k.edit)
					c.f.calls = nil

					err := c.s.Start()
					var running *ErrRunning
					if !errors.As(err, &running) {
						t.Fatalf("start: %v (calls %v)", err, c.f.calls)
					}
					for _, want := range k.says {
						if !strings.Contains(err.Error(), want) {
							t.Errorf("start says %q, without %q", err, want)
						}
					}
					if strings.Contains(err.Error(), k.not) {
						t.Errorf("start says %q, with %q", err, k.not)
					}
					c.onlyLooked()
					if !lockHeld(c.home) {
						t.Error("the daemon ended")
					}
					// install refuses it with the same words.
					if _, install := c.s.Install(); install == nil || install.Error() != err.Error() {
						t.Errorf("install says %v, and start %v", install, err)
					}
				})
			})
		}
	}
}

// The command ends as install does, and never says that it started something.
func TestTheStartCommandBesideAnotherDaemon(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.start()
		writeUnit(t, c.s, "the service")
		out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "--json", "start")
		if code != 2 || !strings.Contains(out, `"code":"daemon_running"`) || !strings.Contains(errb, "another daemon runs") || strings.Contains(out, "started") {
			t.Errorf("exit %d, %q, %q", code, out, errb)
		}
		c.onlyLooked()
	})
}

// A daemon that the service itself runs is no other one: start enables its service again.
func TestStartEnablesTheServiceThatRuns(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		if _, err := c.s.Install(); err != nil {
			t.Fatal(err)
		}
		c.f.calls = nil
		if err := c.s.Start(); err != nil {
			t.Fatal(err)
		}
		if c.f.index(" enable ") < 0 || !lockHeld(c.home) {
			t.Errorf("calls %v, the daemon runs: %v", c.f.calls, lockHeld(c.home))
		}
		c.neverStopped()
	})
}

// When the state of the service cannot be read, nothing is known about the owner of the lock.
func TestStartNeedsTheStateOfTheService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.start()
		writeUnit(t, c.s, "the service")
		c.s.Query = func(string, ...string) (string, error) { return "", errors.New("manager access denied") }
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "manager access denied") {
			t.Errorf("start: %v", err)
		}
		c.onlyLooked()
	})
}

// Nothing holds the account lock for the service manager, so a daemon can still take it after
// the look. Then the order goes out once, and start does not undo it.
func TestStartWhenTheLockIsTakenAfterTheLook(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		writeUnit(t, c.s, "the service")
		orders := 0
		c.s.Run = func(name string, args ...string) error {
			if call := strings.Join(args, " "); strings.Contains(call, "enable --now") || strings.Contains(call, "bootstrap") {
				orders++
				c.start()
			}
			return c.f.run(name, args...)
		}
		if err := c.s.Start(); err != nil || orders != 1 || !lockHeld(c.home) {
			t.Errorf("start: %v, %d orders", err, orders)
		}
		c.neverStopped()
	})
}
