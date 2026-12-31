package daemon

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
		"an older one ran from an unknown file": {func(t *testing.T, c *ensureCase) {
			c.f.loaded = true
			c.answersAs(older)
			writeUnit(t, c.s, "ExecStart=/opt/before/herdsman daemon run")
		}, []string{"herdsman " + older + " was running already"},
			[]string{"the older herdsman", lookAtIt, "not", restartIt, installIt}},
		"another spelling of this one ran": {func(_ *testing.T, c *ensureCase) { c.f.loaded = true; c.answersAs("01.0.0") },
			[]string{"herdsman 01.0.0 was running already"}, []string{lookAtIt, "not", restartIt, installIt, "older", "newer"}},
		"an older one ran from another file": {func(t *testing.T, c *ensureCase) {
			c.f.loaded = true
			c.answersAs(older)
			writeUnit(t, c.s, strings.Replace(c.unit(), "/opt/herdsman", "/opt/before/herdsman", 1))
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
			[]string{"herdsman " + testVersion + " answers now", "the service manager had its service loaded already", "not", "started"}, []string{"not", "herdsman"}},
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
				c.s.Binary, c.s.OnPath = "/opt/herdsman", "/opt/herdsman" // Its name is in the unit.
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

// The advice after a start comes from one look within the time of that start, and a look that
// fails gives none but to look.
func TestTheAdviceLooksOnce(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		text, err := c.s.UnitText()
		if err != nil {
			t.Fatal(err)
		}
		writeUnit(t, c.s, text)
		c.f.loaded = true
		c.answersAs(older)
		c.s.begin()
		end := c.s.end
		c.f.calls = nil
		says(t, c.s.otherVersion(older), restartIt)
		if len(c.f.calls) != 1 || !c.s.end.Equal(end) {
			t.Errorf("it asked %q, and has time until %s, not %s", c.f.calls, c.s.end, end)
		}
		c.s.Query = func(string, ...string) (string, error) { return "", errors.New("no answer") }
		says(t, c.s.otherVersion(older), lookAtIt, "not", restartIt, installIt)
	})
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
		c.s.OnPath = c.s.Binary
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
		says(t, restart(1), "no hello", off+" Look at the daemon with: herdsman daemon status", "not", "outside", "daemon stop")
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
		c.s.OnPath = c.s.Binary
		writeUnit(t, c.s, "the service")
		c.underAnotherLock()
		out, errb, code := adminRun(c.harness, c.s, nil, nil, false, "--json", "restart")
		if code != 2 {
			t.Errorf("restart: exit %d", code)
		}
		says(t, out, `"code":"daemon_running"`, "not", `"restarted"`)
		says(t, errb, stateLockName, "the service is unchanged", "herdsman daemon status", "not", "disabled")
		c.onlyLooked()

		// The manager stops what it runs, and that is not this daemon.
		c.s.Run = func(string, ...string) error { return nil }
		out, errb, code = adminRun(c.harness, c.s, nil, nil, false, "stop")
		if code != 0 || out != "stopped\n" || !lockHeld(c.ph) {
			t.Errorf("stop: exit %d, %q", code, out)
		}
		says(t, errb, "After the stop a daemon held "+filepath.Join(c.ph, stateLockName), "See what it is: herdsman daemon status", "not", "unchanged", "is stopped", "End it")
		c.stop()
		_, errb, _ = adminRun(c.harness, c.s, nil, nil, false, "stop")
		says(t, errb, "not", "a daemon held")
	})
}

// A daemon by hand that has both locks is replaced, as before.
func TestRestartReplacesADaemonByHand(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.s.Binary = filepath.Join(c.dir, "herdsman")
		c.s.OnPath = c.s.Binary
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
// It does not for a daemon by hand in this folder either.
func TestRestartKnowsTheFolderOfTheService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		// Whatever restart does, it starts no program of this computer.
		c.s.Binary = filepath.Join(c.dir, "no-such-program")
		c.s.OnPath = c.s.Binary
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
				"herdsman daemon --private-home '"+other.PrivateHome+"' restart", "To have a service for this folder in its place: herdsman daemon install", "not", "disabled")
			c.onlyLooked()
		}

		// By hand in this folder. Its unit is of another program, so nothing starts that.
		c.f.loaded = false
		c.start()
		writeUnit(t, c.s, strings.Replace(text, "no-such-program", "another", 1))
		c.f.calls = nil
		_, errb, code := adminRun(c.harness, c.s, nil, nil, false, "restart")
		if code != 1 || !lockHeld(c.home) {
			t.Errorf("by hand: exit %d", code)
		}
		says(t, errb, "is for the private home "+other.PrivateHome, "herdsman daemon --private-home '"+other.PrivateHome+"' status", "not", "' restart", "disabled")
		c.onlyLooked()
	})
}

// The daemon by hand and the service are both of this folder, and restart is for another one.
func TestRestartKnowsTheFolderOfTheHolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.s.Binary = filepath.Join(c.dir, "no-such-program")
		c.s.OnPath = c.s.Binary
		c.start()
		empty := *c.s
		empty.PrivateHome = filepath.Join(c.dir, "empty")
		for _, unit := range []string{"", "in another form"} {
			if unit == "" {
				unit, _ = c.s.UnitText()
			}
			writeUnit(t, c.s, unit)
			c.f.calls = nil
			_, err := empty.Restart()
			if _, refused := errors.AsType[*ErrRunning](err); !refused || !strings.HasSuffix(err.Error(), "See what it is: herdsman daemon status") {
				t.Errorf("%v", err)
			}
			c.onlyLooked()
		}
	})
}

// restart can end no daemon that its record does not name, so it turns nothing off before.
func TestRestartRefusesBeforeItTurnsTheServiceOff(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.start()
		writeUnit(t, c.s, "the service")
		recordInLock(t, c.harness, func(l *AccountLock) { *l = AccountLock{} })
		c.f.calls = nil
		if _, err := c.s.Restart(); err == nil || !strings.Contains(err.Error(), "names no process") {
			t.Errorf("%v", err)
		}
		c.onlyLooked()
	})
}

// After a restart outside the service manager a start of the service must not bring back another
// program, which could not read the data any more.
func TestTheWayBackIsForThisProgram(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		own, err := c.s.UnitText()
		if err != nil {
			t.Fatal(err)
		}
		const start, install = "then herdsman daemon start", "run herdsman daemon stop, then herdsman daemon install. It replaces the service file"
		for name, k := range map[string]struct {
			text string
			says []string
		}{
			"this program":    {own, []string{"run herdsman daemon stop, " + start, "not", "install"}},
			"another program": {strings.Replace(own, c.s.Binary, "/opt/herdsman-0.8.0", 1), []string{"another program, /opt/herdsman-0.8.0", install, "your own changes", "not", start}},
			"another folder":  {strings.Replace(own, c.ph, "/other", 1), []string{"herdsman daemon status", "not", "daemon stop", "install", start}},
			"unknown":         {"the service", []string{"herdsman daemon status", "not", "daemon stop", "install", start}},
		} {
			writeUnit(t, c.s, k.text)
			t.Log(name)
			says(t, c.s.backToTheService(true), k.says...)
			says(t, c.s.backToTheService(false), "herdsman daemon status", "not", "daemon stop", "install", start)
		}
		if err := os.Remove(c.s.UnitPath()); err != nil {
			t.Fatal(err)
		}
		says(t, c.s.backToTheService(true), "herdsman daemon status", "not", "daemon stop", "install", start)
	})
}

// The folder is named with --private-home and nowhere else. What start and status advise then
// has to keep the service in it.
func TestTheAdviceKeepsTheFolder(t *testing.T) {
	for _, asks := range []string{"start", "status"} {
		t.Run(asks, func(t *testing.T) {
			onBoth(t, func(t *testing.T, c *ensureCase) {
				t.Setenv("HOME", filepath.Join(c.dir, "u"))
				folder := filepath.Join(c.dir, "a folder")
				if err := os.Mkdir(folder, 0o700); err != nil {
					t.Fatal(err)
				}
				c.ph, c.cfg.PrivateHome, c.s.PrivateHome = folder, folder, folder
				before := *c.s
				before.Binary = "/opt/before/herdsman"
				text, err := before.UnitText()
				if err != nil {
					t.Fatal(err)
				}
				writeUnit(t, c.s, text)
				c.f.loaded = true
				c.answersAs(older)
				run := func(args ...string) (string, int) {
					var out, errs bytes.Buffer
					a := &AdminEnv{Getenv: func(string) string { return "" }, Stdout: &out, Stderr: &errs, Version: testVersion, Supervisor: c.s}
					code := RunDaemon(a, args)
					return errs.String(), code
				}
				said, _ := run("--private-home", folder, asks)
				advice := "herdsman daemon --private-home '" + folder + "' install"
				says(t, said, advice, "not", "herdsman daemon install", "herdsman daemon restart")
				// As a shell reads it.
				if _, code := run("--private-home", folder, "install"); code != 0 {
					t.Errorf("exit %d", code)
				}
				if got := c.s.installedUnit(); got != (installedUnit{c.s.Binary, folder}) {
					t.Errorf("the service is now %q", got)
				}
			})
		})
	}
}

// Every advised command is written by daemonCommand, which names the folder. This finds one that
// a text writes by itself.
func TestNoTextWritesACommandByItself(t *testing.T) {
	command := regexp.MustCompile(`herdsman daemon (--private-home \S+ )?(run|install|uninstall|start|stop|restart|status)\b`)
	allowed := map[string]string{
		"does not match: not herdsman daemon run": "says what a process is",
		"The herdsman daemon (%s) is older than this client (%s). Restart it to load the installed binary: herdsman daemon restart.":                     "for every client, also in the daemon, which knows no folder; status writes its own",
		"The herdsman daemon sent an invalid version (%q). Restart it: herdsman daemon restart.":                                                         "as the one before",
		"The herdsman daemon is older than this client and does not answer its hello. Restart it to load the installed binary: herdsman daemon restart.": "as the one before",
	}
	files, err := filepath.Glob("supervisor*.go")
	if err != nil {
		t.Fatal(err)
	}
	used := map[string]bool{}
	for _, file := range append(files, "admincli.go", "daemon.go", "version.go", "client.go", "stale_setup.go") {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				text, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				if used[text] = true; command.MatchString(text) && allowed[text] == "" {
					t.Errorf("%s has %q", file, text)
				}
			}
			return true
		})
	}
	for text := range allowed {
		if !used[text] {
			t.Errorf("no text is %q any more", text)
		}
	}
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
