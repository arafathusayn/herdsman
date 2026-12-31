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

func writeOwnUnit(t *testing.T, s *Supervisor) {
	t.Helper()
	text, err := s.UnitText()
	if err != nil {
		t.Fatal(err)
	}
	writeUnit(t, s, text)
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
		"of this version":    {func(*AccountLock) {}, []string{"another daemon runs for this user", stop}, "Stop it with"},
		"of another version": {func(l *AccountLock) { l.Version = "0.0.1" }, []string{"version 0.0.1", stop}, "Stop it with"},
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
						writeOwnUnit(t, c.s)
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
		writeOwnUnit(t, c.s)
		l, _ := ReadAccountLock(c.home)
		at := time.Unix(l.Start, 0)
		writeIdentity(t, c.ph, l.PID, c.s.Binary, at)
		c.s.Identity = func(int) (ProcID, error) {
			return ProcID{Executable: c.s.Binary, Args: []string{"herdsman", "daemon", "run"}, Start: at}, nil
		}
		if err := c.s.Start(); err == nil || !strings.Contains(err.Error(), "Stop it with herdsman daemon stop") {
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

// Who holds the lock of the account and who that of the folder decide together, for each of
// the two commands. The table is that of beside.
func TestWhoHoldsTheLocksDecides(t *testing.T) {
	const service, another = 4242, 4343
	records := map[string]func(ph string) string{
		"nobody":  nil,
		"service": func(ph string) string { return lockRecord(service, ph) },
		"another": func(ph string) string { return lockRecord(another, ph) },
		"unclear": func(string) string { return "" },
		// The pid is read before the record turns out to be none.
		"half a record": func(ph string) string {
			return strings.Replace(lockRecord(service, ph), `"version":"1.0.0"`, `"version":1`, 1)
		},
	}
	goesOn := map[string]bool{"nobody": true, "service": true}
	for account, ofAccount := range records {
		for folder, ofFolder := range records {
			for _, command := range []string{"start", "install"} {
				t.Run("account "+account+", folder "+folder+", "+command, func(t *testing.T) {
					onBoth(t, func(t *testing.T, c *ensureCase) {
						writeUnit(t, c.s, "the service")
						var release []func()
						for path, record := range map[string]func(string) string{AccountLockPath(c.home): ofAccount, filepath.Join(c.ph, stateLockName): ofFolder} {
							if record != nil {
								release = append(release, holdLock(t, path, record(c.ph)))
							} else if err := os.WriteFile(path, []byte(lockRecord(another, c.ph)), 0o600); err != nil {
								t.Fatal(err) // What a daemon that ended has left there.
							}
						}
						// The service runs, whatever it holds.
						c.s.Query = func(name string, args ...string) (string, error) {
							if name == "launchctl" {
								return "\tpid = 4242\n", nil
							}
							return "ActiveState=active\nMainPID=4242\n", nil
						}
						orders := 0
						c.s.Run = func(_ string, args ...string) error {
							orders++
							if args[0] == "bootout" {
								for _, free := range release {
									free()
								}
							}
							return nil
						}
						c.slowClock(nil)
						var err error
						if command == "start" {
							err = c.s.Start()
						} else {
							_, err = c.s.Install()
						}
						_, refused := errors.AsType[*ErrRunning](err)
						if good := goesOn[account] && goesOn[folder]; refused == good || good != (orders > 0) {
							t.Errorf("%v, after %d orders", err, orders)
						}
						if refused && c.unit() != "the service" {
							t.Error("the service file is another one")
						}
					})
				})
			}
		}
	}
}

func lockRecord(pid int, ph string) string {
	b, _ := encode(AccountLock{PID: pid, Version: "1.0.0", Start: 1, PrivateHome: ph, Socket: SocketPath(ph)})
	return string(b)
}

// The service runs in one folder, and install is to move it to one that a daemon by hand has.
func TestInstallLeavesTheServiceInItsFolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		if _, err := c.s.Install(); err != nil {
			t.Fatal(err)
		}
		before := c.unit()
		other := newEnsureCase(t, c.s.goos())
		other.underAnotherLock()
		// Both daemons run in this process, so the record gets another pid.
		if err := os.WriteFile(filepath.Join(other.ph, stateLockName), []byte(lockRecord(os.Getppid(), other.ph)), 0o600); err != nil {
			t.Fatal(err)
		}
		c.f.calls = nil
		c.s.PrivateHome = other.ph
		_, err := c.s.Install()
		if _, refused := errors.AsType[*ErrRunning](err); !refused || !strings.Contains(err.Error(), filepath.Join(other.ph, stateLockName)) {
			t.Errorf("install: %v", err)
		}
		c.onlyLooked()
		if c.unit() != before || !lockHeld(c.home) || !lockHeld(other.ph) {
			t.Error("the service or the other daemon is not as before")
		}
	})
}

// The installed service is for one folder, and start is called for another one.
func TestStartKnowsTheFolderOfTheService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		for _, folder := range []string{filepath.Join(c.dir, `an "other" $%\ folder & more`), c.ph + "/", "link", ""} {
			unit := *c.s
			unit.PrivateHome = folder
			good := folder != "" && !strings.Contains(folder, "other")
			if folder == "link" {
				unit.PrivateHome = filepath.Join(c.dir, "link")
				linkTo(t, c.ph, unit.PrivateHome)
			}
			text, err := unit.UnitText()
			if err != nil {
				t.Fatal(err)
			}
			if folder == "" { // Somebody wrote it in another form, which start takes as it is.
				text, good = strings.ReplaceAll(text, "--private-home", "--private-home="), true
			}
			writeUnit(t, c.s, text)
			if got := c.s.installedUnit(); folder != "" && got != (installedUnit{c.s.Binary, unit.PrivateHome}) {
				t.Errorf("the unit is for %q, and it reads %q", unit.PrivateHome, got)
			}
			c.f.calls = nil
			switch err := c.s.Start(); {
			case good && err != nil:
				t.Errorf("a unit for %q: %v", folder, err)
			case !good && (err == nil || !strings.Contains(err.Error(), "is for the private home "+folder+" and not for "+c.ph) || !strings.Contains(err.Error(), "--private-home "+shellWord(folder)+" start") || !strings.Contains(err.Error(), "herdsman daemon --private-home "+c.ph+" install. It replaces the service file")):
				t.Errorf("a unit for %q: %v", folder, err)
			case !good:
				c.onlyLooked()
			}
			c.stop()
			c.f.loaded = false
		}
	})
}
