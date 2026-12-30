package daemon

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
	const stop, status = "try herdsman daemon stop, or use it", "herdsman daemon status"
	for name, k := range map[string]struct {
		edit func(*AccountLock)
		says []string
		not  string
	}{
		"of this version":    {func(*AccountLock) {}, []string{"another daemon runs for this user", stop}, "stop it with"},
		"of another version": {func(l *AccountLock) { l.Version = "0.0.1" }, []string{"version 0.0.1", stop}, "stop it with"},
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

// A daemon that stop can signal is stopped by it for sure.
func TestStartAdvisesAStopThatWorks(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.start()
		writeUnit(t, c.s, "the service")
		l, _ := ReadAccountLock(c.home)
		at := time.Unix(l.Start, 0)
		writeIdentity(t, c.ph, l.PID, c.s.Binary, at)
		c.s.Identity = func(int) (ProcID, error) {
			return ProcID{Executable: c.s.Binary, Args: []string{"herdsman", "daemon", "run"}, Start: at}, nil
		}
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "stop it with herdsman daemon stop") {
			t.Errorf("start: %v", err)
		}
		c.onlyLooked()
	})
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

// underAnotherLock starts the daemon by hand as HERDSMAN_STATE_DIR with the usual folder does:
// its account lock is inside the folder, so the one of the account is free.
func (c *ensureCase) underAnotherLock() {
	c.t.Helper()
	c.cfg.Home = c.ph
	c.start()
	if lockHeld(c.home) || !lockHeld(c.ph) {
		c.t.Fatal("the daemon has the other lock")
	}
}

// The service could not take the lock of the folder beside such a daemon, although the account
// lock is free. A stop would not find it either, so none is advised.
func TestTheServiceIsLeftAloneBesideADaemonOfTheSameFolder(t *testing.T) {
	for _, command := range []string{"start", "install"} {
		for _, installed := range []bool{true, false} {
			t.Run(command+map[bool]string{true: ", installed", false: ", not installed"}[installed], func(t *testing.T) {
				onBoth(t, func(t *testing.T, c *ensureCase) {
					c.underAnotherLock()
					if installed {
						writeUnit(t, c.s, "the service")
					}
					out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "--json", command)
					if code != 2 || !strings.Contains(out, `"code":"daemon_running"`) || strings.Contains(out, `"started"`) || strings.Contains(out, `"installed"`) {
						t.Errorf("exit %d, %q", code, out)
					}
					if !strings.Contains(errb, stateLockName) || !strings.Contains(errb, "the service is unchanged") || !strings.Contains(errb, "herdsman daemon status") || strings.Contains(errb, "daemon stop") {
						t.Errorf("it says %q", errb)
					}
					c.onlyLooked()
					if c.s.Installed() != installed || installed && c.unit() != "the service" {
						t.Error("the service file is another one")
					}
				})
			})
		}
	}
}

// The service's own daemon can hold the lock of the folder in that way too, as with a drop-in
// that sets the variable.
func TestStartKnowsTheServicesOwnLockOfTheFolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.underAnotherLock()
		c.f.loaded = true
		if err := c.s.Start(); err != nil || c.f.index(" enable ") < 0 {
			t.Errorf("start: %v (calls %v)", err, c.f.calls)
		}
	})
}

// A daemon of another folder, with locks of its own, is no matter of this service.
func TestStartBesideADaemonOfAnotherFolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		other := newHarness(t)
		other.stop()
		other.cfg.Home = other.ph
		other.start()
		writeUnit(t, c.s, "the service")
		if err := c.s.Start(); err != nil || !lockHeld(c.home) || !lockHeld(other.ph) {
			t.Errorf("start: %v", err)
		}
	})
}

// A lock of the folder that cannot be checked is not a free one.
func TestStartNeedsTheLockOfTheFolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		writeUnit(t, c.s, "the service")
		lock := filepath.Join(c.ph, stateLockName)
		if err := os.RemoveAll(lock); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(lock, lock); err != nil {
			t.Fatal(err)
		}
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), lock) {
			t.Errorf("start: %v", err)
		}
		c.onlyLooked()
	})
}

// A daemon that is just starting holds its lock a moment before its record is there. One more
// look tells then. A daemon that runs outside the service is refused without one.
func TestStartLooksTwiceAtADaemonThatIsStarting(t *testing.T) {
	ended := exec.Command("/usr/bin/true")
	if err := ended.Run(); err != nil {
		t.Skip(err)
	}
	for name, k := range map[string]struct {
		before func(*AccountLock)
		loaded bool // the service manager has it from the beginning
		looks  int
		good   bool
	}{
		"no record yet":                        {func(l *AccountLock) { *l = AccountLock{} }, false, 1, true},
		"the record of a process that ended":   {func(l *AccountLock) { l.PID = ended.Process.Pid }, false, 1, true},
		"a loaded service, and another record": {func(l *AccountLock) { l.PID = 1 }, true, 1, true},
		"still no record":                      {func(l *AccountLock) { *l = AccountLock{} }, false, 1, false},
		"a daemon by hand":                     {func(*AccountLock) {}, false, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				c.start()
				writeUnit(t, c.s, "the service")
				c.f.loaded = k.loaded
				recorded, _ := ReadAccountLock(c.home)
				recordInLock(t, c.harness, k.before)
				looks := 0
				c.s.Sleep = func(d time.Duration) {
					looks++
					if d >= time.Second {
						t.Errorf("it waits %s", d)
					}
					if k.good {
						c.f.loaded = true
						writeLock(t, c.home, recorded)
					}
				}
				err := c.s.Start()
				var running *ErrRunning
				if k.good != (err == nil) || err != nil && !errors.As(err, &running) || looks != k.looks {
					t.Errorf("start: %v, after %d more looks", err, looks)
				}
				if !k.good {
					c.onlyLooked()
				}
			})
		})
	}
}
