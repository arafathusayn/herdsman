package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// answersAs makes the daemon of c answer with another version from now on.
func (c *ensureCase) answersAs(version string) {
	c.t.Helper()
	c.stop()
	c.cfg.Version = version
	c.start()
}

// says fails for each text that is missing in got, and for each one after "not" that is there.
func says(t *testing.T, got string, texts ...string) {
	t.Helper()
	want := true
	for _, text := range texts {
		if text == "not" {
			want = false
		} else if strings.Contains(got, text) != want {
			t.Errorf("wanted %v for %q in %q", want, text, got)
		}
	}
}

const (
	older, newer = "0.9.0", "2.0.0"
	restartIt    = "run: herdsman daemon restart"
	installIt    = "run: herdsman daemon install"
	export       = "make an export with the herdsman that runs now"
	lookAtIt     = "herdsman daemon status"
)

// start says what answered before it and after it, and what helps when that is not this version.
func TestTheStartCommandSaysWhatAnswers(t *testing.T) {
	for name, k := range map[string]struct {
		before func(*testing.T, *ensureCase)
		out    []string
		advice []string
	}{
		"nothing ran": {func(*testing.T, *ensureCase) {},
			[]string{"started herdsman " + testVersion, "not", "already"}, []string{"not", "herdsman"}},
		"it ran": {func(_ *testing.T, c *ensureCase) { c.f.loaded = true; c.start() },
			[]string{"herdsman " + testVersion + " was running already", "not", "started"}, []string{"not", "herdsman"}},
		"an older one ran": {func(_ *testing.T, c *ensureCase) { c.f.loaded = true; c.answersAs(older) },
			[]string{"herdsman " + older + " was running already", "not", "started"},
			[]string{"This is herdsman " + testVersion + ", and the daemon is the older herdsman " + older, "let running work finish", export, restartIt, "not", installIt}},
		"an older one ran from another file": {func(t *testing.T, c *ensureCase) {
			c.f.loaded = true
			c.answersAs(older)
			writeUnit(t, c.s, "ExecStart=/opt/before/herdsman daemon run")
		}, []string{"herdsman " + older + " was running already"},
			[]string{export, installIt, "replaces the service file", "your own changes", "not", restartIt}},
		"a newer one ran": {func(_ *testing.T, c *ensureCase) { c.f.loaded = true; c.answersAs(newer) },
			[]string{"herdsman " + newer + " was running already"},
			[]string{"the newer herdsman " + newer, "install herdsman " + newer + " on PATH", "not", restartIt, installIt, export}},
		"a build from source ran": {func(_ *testing.T, c *ensureCase) { c.f.loaded = true; c.answersAs("devel+0123456") },
			[]string{"herdsman devel+0123456 was running already"}, []string{lookAtIt, "not", restartIt, installIt, "older", "newer"}},
		"an older one was started": {func(_ *testing.T, c *ensureCase) { c.cfg.Version = older },
			[]string{"started herdsman " + older, "not", "already"}, []string{export, restartIt}},
		"the service was starting": {func(_ *testing.T, c *ensureCase) { c.f.loaded = true; c.slowClock(func(int) { c.start() }) },
			[]string{"herdsman " + testVersion + " answers now", "its service was running or starting already", "not", "started"}, []string{"not", "herdsman"}},
		"it was replaced meanwhile": {func(_ *testing.T, c *ensureCase) {
			c.f.loaded = true
			c.answersAs(older)
			c.s.Run = func(name string, args ...string) error {
				if strings.Contains(strings.Join(args, " "), "enable") && c.cfg.Version == older {
					c.answersAs(testVersion)
				}
				return c.f.run(name, args...)
			}
		}, []string{"herdsman " + older + " answered before this command, and herdsman " + testVersion + " answers now", "not", "started"}, []string{"not", "herdsman"}},
		"somebody took the lock meanwhile": {func(t *testing.T, c *ensureCase) {
			c.s.Run = func(name string, args ...string) error {
				if c.cancel == nil {
					c.answersAs(older)
				}
				return nil
			}
		}, []string{older}, []string{lookAtIt, "not", restartIt, installIt}},
	} {
		t.Run(name, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				c.s.Binary = "/opt/herdsman" // Its name is in the unit.
				text, err := c.s.UnitText()
				if err != nil {
					t.Fatal(err)
				}
				writeUnit(t, c.s, text)
				k.before(t, c)
				out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "start")
				if code != 0 {
					t.Errorf("exit %d", code)
				}
				says(t, out, k.out...)
				says(t, errb, k.advice...)
			})
		})
	}
}

// The fields for programs stay, and the new one is there only for what was seen.
func TestTheStartCommandInJSON(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		text, err := c.s.UnitText()
		if err != nil {
			t.Fatal(err)
		}
		writeUnit(t, c.s, text)
		out, _, _ := adminRun(c.harness, c.s, nil, nil, false, "--json", "start")
		says(t, out, `"started":true`, `"version":"`+testVersion+`"`, "not", "already_running")
		out, _, _ = adminRun(c.harness, c.s, nil, nil, false, "--json", "start")
		says(t, out, `"started":true`, `"version":"`+testVersion+`"`, `"already_running":true`)
	})
}

// A daemon that does not say its version gets no advice that needs one.
func TestTheAdviceNeedsAVersion(t *testing.T) {
	c := newEnsureCase(t, "linux")
	says(t, c.s.otherVersion(""), "does not say its version", lookAtIt, "not", restartIt, installIt)
	says(t, startedWords("", true, "", true), "a herdsman that does not say its version was running already", "not", "started")
}

// Without a service manager the reason is said, and to run the daemon in the foreground is
// advice only where a daemon is missing and nothing else can run one.
func TestWithoutAServiceManager(t *testing.T) {
	const reach, session, find, runIt = "could not be reached", "XDG_RUNTIME_DIR is not set", "systemctl was not found", "herdsman daemon run"
	noBus := errors.New("systemctl --user: exit status 1: Failed to connect to bus: No medium found")
	noFile := errors.New(`systemctl --user: exec: "systemctl": executable file not found in $PATH: `)
	for name, k := range map[string]struct {
		cause error
		dir   string
		says  []string
	}{
		"no session":            {noBus, "", []string{reach, session, "Log in as this user", "No medium found", "not", find}},
		"no session, but a dir": {noBus, "/run/user/1", []string{reach, "Log in as this user", "not", session, find}},
		"no systemctl":          {noFile, "", []string{find, "not", reach, session, "Log in"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_RUNTIME_DIR", k.dir)
			c := newEnsureCase(t, "linux")
			c.s.Query = func(string, ...string) (string, error) { return "", k.cause }
			c.s.Run = func(string, ...string) error { return k.cause }
			for _, command := range []string{"install", "start"} {
				_, errb, code := adminRun(c.harness, c.s, nil, nil, false, command)
				if code != 1 || c.s.Installed() {
					t.Errorf("%s: exit %d", command, code)
				}
				says(t, errb, append([]string{runIt, "When no other daemon runs or starts", "make an export"}, k.says...)...)
			}
			if err := c.ensure(); err == nil {
				t.Error("no error")
			} else {
				says(t, err.Error(), append([]string{runIt, "make an export"}, k.says...)...)
			}
			// With a service file the manager of another session can run the daemon.
			writeUnit(t, c.s, "the service")
			for _, command := range []string{"start", "stop", "uninstall", "restart"} {
				_, errb, code := adminRun(c.harness, c.s, nil, nil, false, command)
				if code != 1 {
					t.Errorf("%s: exit %d", command, code)
				}
				says(t, errb, append(slices.Clone(k.says), "not", runIt)...)
			}
		})
	}
}

// Each kind of mask has its own command.
func TestTheCommandAgainstAMask(t *testing.T) {
	const forever, session = "systemctl --user unmask herdsman-daemon.service", "systemctl --user unmask --runtime herdsman-daemon.service"
	for name, k := range map[string]struct {
		answer string
		says   []string
	}{
		"for this session": {"UnitFileState=masked-runtime\n", []string{session, "not", forever, "administrator"}},
		"of an unknown kind": {"UnitFileState=masked\n",
			[]string{"stays after a restart of the computer, run " + forever + ".", "does not, run " + session + ".", "administrator"}},
		"without an answer": {"", []string{forever, session, "administrator"}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newEnsureCase(t, "linux")
			c.s.Query = func(name string, args ...string) (string, error) {
				if slices.Contains(args, "LoadState") {
					out := "LoadState=masked\nFragmentPath=\nDropInPaths=\nNeedDaemonReload=no\n"
					if slices.Contains(args, "UnitFileState") {
						out += k.answer
					}
					return out, nil
				}
				return c.f.query(name, args...)
			}
			err := c.ensure()
			if err == nil {
				t.Fatal("no error")
			}
			says(t, err.Error(), k.says...)
		})
	}
}

// Another command can enable the service while stop runs. stop says what it saw then.
func TestTheStopCommandLooksOnceMore(t *testing.T) {
	const text = "still enabled"
	for name, k := range map[string]struct {
		state string
		err   error
		says  bool
	}{
		"enabled":                {"ActiveState=inactive\nUnitFileState=enabled\n", nil, true},
		"enabled, and it failed": {"ActiveState=failed\nUnitFileState=enabled\n", nil, true},
		"off":                    {"ActiveState=inactive\nUnitFileState=disabled\n", nil, false},
		"it runs again":          {"ActiveState=active\nUnitFileState=enabled\n", nil, false},
		"half an answer":         {"UnitFileState=enabled\n", nil, false},
		"no answer":              {"", errors.New("no answer"), false},
	} {
		t.Run(name, func(t *testing.T) {
			for _, json := range []bool{false, true} {
				c := newEnsureCase(t, "linux")
				if _, err := c.s.Install(); err != nil {
					t.Fatal(err)
				}
				c.s.Query = func(name string, args ...string) (string, error) {
					if slices.Contains(args, "UnitFileState") && !slices.Contains(args, "LoadState") {
						if c.f.index("--user stop") < 0 {
							t.Error("it asked before the stop")
						}
						return k.state, k.err
					}
					return c.f.query(name, args...)
				}
				args := []string{"stop"}
				if json {
					args = []string{"--json", "stop"}
				}
				out, errb, code := adminRun(c.harness, c.s, nil, nil, false, args...)
				if code != 0 || strings.Contains(errb, text) != k.says {
					t.Errorf("exit %d, %q", code, errb)
				}
				if k.says {
					state := "inactive"
					if strings.Contains(k.state, "failed") {
						state = "failed"
					}
					says(t, errb, "At the last check the service was "+state, "when you log in", "wait", "herdsman daemon stop")
				}
				if want := "stopped\n"; !json && out != want {
					t.Errorf("stdout %q", out)
				}
				if json {
					says(t, out, `"stopped":true`)
					if strings.Contains(out, `"still_enabled":true`) != k.says {
						t.Errorf("stdout %q", out)
					}
				}
			}
		})
	}
}

// restart starts a daemon by hand when the service does not run one, and turns the service
// off for that. The person has to know.
func TestTheRestartCommandSaysThatTheServiceIsOff(t *testing.T) {
	const off = "The installed service is disabled."
	onBoth(t, func(t *testing.T, c *ensureCase) {
		// The program that restart runs. The test starts the daemon in its place.
		c.s.Binary = filepath.Join(c.dir, "herdsman")
		if err := os.WriteFile(c.s.Binary, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		c.s.Sleep = func(time.Duration) {
			if c.cancel == nil {
				c.start()
			}
		}
		restart := func(want int) string {
			t.Helper()
			_, errb, code := adminRun(c.harness, c.s, nil, nil, false, "restart")
			if code != want {
				t.Fatalf("exit %d: %s", code, errb)
			}
			return errb
		}

		says(t, restart(0), "not", off) // Nothing is installed.
		c.stop()
		if _, err := c.s.Install(); err != nil {
			t.Fatal(err)
		}
		says(t, restart(0), "not", off) // The service runs the daemon.
		if err := c.s.Stop(); err != nil {
			t.Fatal(err)
		}
		says(t, restart(0), "Restarted herdsman "+testVersion+" outside the service manager. "+off, "To return to the service, run herdsman daemon stop, then herdsman daemon start")

		// The daemon does not come up by hand either.
		c.stop()
		c.s.Sleep = func(d time.Duration) { time.Sleep(d) }
		c.s.Wait = 300 * time.Millisecond
		says(t, restart(1), "no hello", off, "not", "outside")
		// The service could not be turned off.
		c.f.fail = map[string]error{"disable": errors.New("no")}
		says(t, restart(1), "not", off)
	})
}

// A daemon that has only the lock of the folder would answer in the place of the one that
// restart starts. So restart changes nothing then. A stop does not find it, and says so.
func TestRestartAndStopSeeADaemonOfTheSameFolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.s.Binary = filepath.Join(c.dir, "no-such-program")
		writeUnit(t, c.s, "the service")
		c.underAnotherLock()
		out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "--json", "restart")
		if code != 2 {
			t.Errorf("restart: exit %d", code)
		}
		says(t, out, `"code":"daemon_running"`, "not", `"restarted"`)
		says(t, errb, stateLockName, "the service is unchanged", c.s.statusHere(), "not", "disabled")
		c.onlyLooked()

		// The manager stops what it runs, and that is not this daemon.
		c.s.Run = func(string, ...string) error { return nil }
		out, errb, code = adminRun(c.harness, c.s, nil, nil, false, "stop")
		if code != 0 || out != "stopped\n" || !lockHeld(c.ph) {
			t.Errorf("stop: exit %d, %q", code, out)
		}
		says(t, errb, "The service is stopped, but a daemon still holds "+filepath.Join(c.ph, stateLockName), c.s.statusHere(), "not", "unchanged")
		c.stop()
		_, errb, _ = adminRun(c.harness, c.s, nil, nil, false, "stop")
		says(t, errb, "not", "still holds")
	})
}

// A daemon by hand that has both locks is replaced, as before.
func TestRestartReplacesADaemonByHand(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.s.Binary = filepath.Join(c.dir, "herdsman")
		if err := os.WriteFile(c.s.Binary, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		c.start()
		l, _ := ReadAccountLock(c.home)
		at := time.Unix(l.Start, 0)
		writeIdentity(t, c.ph, l.PID, c.s.Binary, at)
		c.s.Identity = func(int) (ProcID, error) {
			return ProcID{Executable: c.s.Binary, Args: []string{"herdsman", "daemon", "run"}, Start: at}, nil
		}
		ended := 0
		c.s.Signal = func(int, syscall.Signal) error { ended++; c.stop(); return nil }
		c.s.Sleep = func(time.Duration) {
			if c.cancel == nil {
				c.start()
			}
		}
		if v, err := c.s.Restart(); err != nil || v != testVersion || ended != 1 {
			t.Errorf("%q, %v, ended %d", v, err, ended)
		}
	})
}

// restart would restart the service of the other folder, or turn it off, and wait here in vain.
// A daemon by hand in this folder is replaced all the same.
func TestRestartKnowsTheFolderOfTheService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		// Whatever restart does, it starts no program of this computer.
		c.s.Binary = filepath.Join(c.dir, "no-such-program")
		other := *c.s
		other.PrivateHome = filepath.Join(c.dir, "other folder")
		text, err := other.UnitText()
		if err != nil {
			t.Fatal(err)
		}
		writeUnit(t, c.s, text)
		for _, runs := range []bool{false, true} {
			c.f.loaded, c.f.calls = runs, nil
			_, errb, code := adminRun(c.harness, c.s, nil, nil, false, "restart")
			if code != 1 {
				t.Errorf("the service runs: %v, exit %d", runs, code)
			}
			says(t, errb, "is for the private home "+other.PrivateHome+" and not for "+c.ph,
				"herdsman daemon --private-home '"+other.PrivateHome+"' restart", "herdsman daemon --private-home "+c.ph+" install", "not", "disabled")
			c.onlyLooked()
		}

		c.f.loaded = false
		c.start()
		l, _ := ReadAccountLock(c.home)
		at := time.Unix(l.Start, 0)
		writeIdentity(t, c.ph, l.PID, c.s.Binary, at)
		c.s.Identity = func(int) (ProcID, error) {
			return ProcID{Executable: c.s.Binary, Args: []string{"herdsman", "daemon", "run"}, Start: at}, nil
		}
		// The manager stops what it runs, and that is not this daemon.
		c.s.Run = func(string, ...string) error { return nil }
		ended := 0
		c.s.Signal = func(int, syscall.Signal) error { ended++; c.stop(); return nil }
		if _, err := c.s.Restart(); err == nil || ended != 1 || !strings.Contains(err.Error(), "no-such-program") {
			t.Errorf("by hand: %v, ended %d", err, ended)
		}
	})
}

// A daemon by hand in another folder never answers here. The command that is named looks at that
// folder, and without one there is none.
func TestEnsureNamesTheFolderOfTheOtherDaemon(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.start()
		for folder, look := range map[string]string{"/other/a b": "See what it is: herdsman daemon --private-home '/other/a b' status", "": ""} {
			recordInLock(t, c.harness, func(l *AccountLock) { l.PrivateHome, l.Socket = folder, "/other/daemon.sock" })
			err := c.ensure()
			if _, running := errors.AsType[*ErrRunning](err); !running {
				t.Fatalf("%q: %v", folder, err)
			}
			says(t, err.Error(), "another daemon runs for this user", look, "not", "daemon stop", "unchanged")
			if look == "" {
				says(t, err.Error(), "not", "herdsman daemon")
			}
		}
		c.onlyLooked()
	})
}
