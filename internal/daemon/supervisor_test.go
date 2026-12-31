package daemon

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeSupervisor records supervisor calls and acts on the harness's
// daemon as launchctl or systemctl would, with their loaded state: a
// bootstrap of a loaded service fails as launchctl's does.
type fakeSupervisor struct {
	h      *harness
	calls  []string
	loaded bool
	fail   map[string]error
	unit   string // the service file, which systemctl looks for
}

func (f *fakeSupervisor) run(name string, args ...string) error {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	for sub, err := range f.fail {
		if strings.Contains(call, sub) {
			return err
		}
	}
	switch {
	case strings.Contains(call, "bootout") || strings.HasSuffix(call, "stop "+systemdUnit):
		if !f.loaded && strings.Contains(call, "bootout") {
			return errors.New("Boot-out failed: 3: No such process")
		}
		f.loaded = false
		f.h.stop()
	case strings.Contains(call, "bootstrap"):
		if f.loaded {
			return errors.New("Bootstrap failed: 5: Input/output error")
		}
		f.loaded = true
		if f.h.cancel == nil {
			f.h.start()
		}
	case strings.Contains(call, "enable --now"):
		f.loaded = true
		if f.h.cancel == nil {
			f.h.start()
		}
	case strings.Contains(call, "kickstart") || strings.Contains(call, "restart "+systemdUnit):
		f.h.restart()
	}
	return nil
}

func (f *fakeSupervisor) query(name string, args ...string) (string, error) {
	call := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call)
	pid := 0
	if f.h.cancel != nil {
		pid = os.Getpid()
	}
	if strings.Contains(call, "launchctl print") {
		if !f.loaded {
			return "", errors.New("Could not find service")
		}
		return fmt.Sprintf("gui/501/ai.herdsman.daemon = {\n\tpid = %d\n}\n", pid), nil
	}
	if strings.Contains(call, "LoadState") {
		state, file := "not-found", ""
		if exists(f.unit) {
			state, file = "loaded", f.unit
		}
		out := "LoadState=" + state + "\nNeedDaemonReload=no\n"
		if file != "" || slices.Contains(args, "--all") {
			out += "FragmentPath=" + file + "\n"
		}
		if slices.Contains(args, "--all") {
			out += "DropInPaths=\n"
		}
		return out, nil
	}
	if !f.loaded {
		return "ActiveState=inactive\nMainPID=0\n", nil
	}
	return fmt.Sprintf("ActiveState=active\nMainPID=%d\n", pid), nil
}

func (f *fakeSupervisor) index(sub string) int {
	for i, c := range f.calls {
		if strings.Contains(c, sub) {
			return i
		}
	}
	return -1
}

func newSup(t *testing.T, goos string) (*harness, *fakeSupervisor, *Supervisor) {
	// The folder is the usual one of its home, so that the advice does not name it.
	h := newAccountHarnessWith(t, func(dir string, cfg *Config) {
		cfg.Home, cfg.PrivateHome = dir, filepath.Join(dir, ".herdsman-private")
	})
	h.home, h.ph = h.cfg.Home, h.cfg.PrivateHome
	t.Setenv("HOME", h.home)
	h.setDefaultBackend("herdr-tui")
	f := &fakeSupervisor{h: h}
	home := filepath.Join(h.dir, "uhome")
	_ = os.MkdirAll(home, 0o700)
	s := &Supervisor{Home: h.home, PrivateHome: h.ph, Binary: "/usr/local/bin/herdsman", Version: testVersion, GOOS: goos, Plain: h.ph, OnPath: "/usr/local/bin/herdsman",
		Run: f.run, Query: f.query, Wait: 3 * time.Second,
		Identity: func(int) (ProcID, error) {
			return ProcID{}, errors.New("no identity in this test")
		},
		Signal: func(int, syscall.Signal) error {
			t.Error("signalled without an identity check")
			return nil
		}}
	f.unit = s.UnitPath()
	return h, f, s
}

func TestInstallWritesUnit(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, f, s := newSup(t, goos)
			// Installing while a daemon runs outside the supervisor is refused.
			if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "another daemon runs") {
				t.Fatalf("got %v", err)
			}
			h.stop()
			v, err := s.Install()
			if err != nil || v != testVersion {
				t.Fatalf("install: %q %v (calls %v)", v, err, f.calls)
			}
			b, _ := os.ReadFile(s.UnitPath())
			text := string(b)
			if !strings.Contains(text, "/usr/local/bin/herdsman") || !strings.Contains(text, h.ph) {
				t.Fatalf("unit:\n%s", text)
			}
			if goos == "darwin" {
				if !strings.Contains(text, "<key>KeepAlive</key>") || !strings.HasSuffix(s.UnitPath(), "Library/LaunchAgents/ai.herdsman.daemon.plist") {
					t.Fatalf("plist:\n%s", text)
				}
				if f.index("launchctl bootstrap") < 0 {
					t.Fatalf("calls %v", f.calls)
				}
			} else {
				if !strings.Contains(text, "Restart=always") || !strings.Contains(text, "StartLimitIntervalSec=0") || !strings.HasSuffix(s.UnitPath(), ".config/systemd/user/herdsman-daemon.service") {
					t.Fatalf("unit:\n%s", text)
				}
				if f.index("systemctl --user enable --now") < 0 {
					t.Fatalf("calls %v", f.calls)
				}
			}
		})
	}
}

func TestStopStaysStopped(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, f, s := newSup(t, goos)
			h.stop()
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			if err := s.Stop(); err != nil {
				t.Fatalf("stop: %v (calls %v)", err, f.calls)
			}
			disable, stop := f.index(" disable "), f.index("bootout")
			if goos == "linux" {
				stop = f.index("stop " + systemdUnit)
			}
			if disable < 0 || stop < 0 || disable > stop {
				t.Fatalf("automatic restart not disabled before the stop: %v", f.calls)
			}
			if lockHeld(h.home) {
				t.Fatal("the lock is still held")
			}
		})
	}
}

func TestUninstallRemovesUnit(t *testing.T) {
	h, f, s := newSup(t, "linux")
	h.stop()
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if err := s.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if exists(s.UnitPath()) || lockHeld(h.home) {
		t.Fatal("unit or daemon left")
	}
	if f.calls[len(f.calls)-1] != "systemctl --user daemon-reload" {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestUninstallStaysStopped(t *testing.T) {
	h, f, s := newSup(t, "darwin")
	h.stop()
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if err := s.Uninstall(); err != nil {
		t.Fatal(err)
	}
	if f.index("launchctl disable") < 0 || f.index("launchctl disable") > f.index("launchctl bootout") {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestRestartWaitsForHello(t *testing.T) {
	h, _, s := newSup(t, "darwin")
	h.stop()
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Restart(); err != nil || v != testVersion {
		t.Fatalf("%q %v", v, err)
	}
	s.Version = "9.9.9"
	if _, err := s.Restart(); err == nil || !strings.Contains(err.Error(), "not this client's 9.9.9") {
		t.Fatalf("unequal versions: %v", err)
	} else if strings.Contains(err.Error(), " install") {
		t.Fatalf("the unit already starts this herdsman: %v", err)
	}
}

// TestRestartStaleUnit: a unit that was written for another version's file
// starts that version again, or nothing once the file is gone; the failure
// says to write the unit again, and install then does so.
func TestRestartStaleUnit(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, f, s := newSup(t, goos)
			h.stop()
			s.Binary = filepath.Join(h.dir, "gone", "herdsman")
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			s.Binary, s.Version = "/opt/next/herdsman", "9.9.9"
			stale := func(when string) {
				t.Helper()
				_, err := s.Restart()
				if err == nil || !strings.Contains(err.Error(), s.UnitPath()) || !strings.Contains(err.Error(), "/opt/next/herdsman daemon --private-home "+h.ph+" install") {
					t.Fatalf("%s: %v", when, err)
				}
			}
			stale("the unit starts the old version")
			f.fail = map[string]error{"kickstart": errors.New("no such file"), "restart " + systemdUnit: errors.New("no such file")}
			stale("the manager cannot start the old version")
			// While its program is there, its version is not known, and can be newer.
			_ = os.MkdirAll(filepath.Join(h.dir, "gone"), 0o700)
			if err := os.WriteFile(filepath.Join(h.dir, "gone", "herdsman"), nil, 0o700); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Restart(); err == nil || strings.Contains(err.Error(), " install") || !strings.Contains(err.Error(), "/opt/next/herdsman daemon status") {
				t.Fatalf("the program is there: %v", err)
			}
			f.fail, s.Version = nil, "0.1.0"
			if _, err := s.Restart(); err == nil || strings.Contains(err.Error(), h.ph+" install") || !strings.Contains(err.Error(), "the newer herdsman "+testVersion) {
				t.Fatalf("the daemon is newer: %v", err)
			}
			s.Version = testVersion
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			if b, _ := os.ReadFile(s.UnitPath()); !strings.Contains(string(b), s.Binary) {
				t.Fatalf("install kept the old unit:\n%s", b)
			}
		})
	}
}

func TestStopWaitsForLock(t *testing.T) {
	h, _, s := newSup(t, "linux")
	h.stop()
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	// A supervisor that does not stop the daemon: stop fails after the wait.
	s.Run = func(string, ...string) error { return nil }
	s.Query = func(string, ...string) (string, error) {
		return fmt.Sprintf("ActiveState=active\nMainPID=%d\n", os.Getpid()), nil
	}
	s.Wait = 300 * time.Millisecond
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "still holds the account lock") {
		t.Fatalf("got %v", err)
	}
}

// TestInstallMakesLogFolderFirst: launchd opens StandardErrorPath before
// the daemon runs, so a fresh private home's daemon folder exists, mode
// 700, when bootstrap runs.
func TestInstallMakesLogFolderFirst(t *testing.T) {
	h, f, s := newSup(t, "darwin")
	h.stop()
	_ = os.RemoveAll(filepath.Join(h.ph, "daemon"))
	run := f.run
	s.Run = func(name string, args ...string) error {
		if strings.Contains(strings.Join(args, " "), "bootstrap") {
			st, err := os.Stat(filepath.Join(h.ph, "daemon"))
			if err != nil || st.Mode().Perm() != 0o700 {
				t.Errorf("no private log folder at bootstrap: %v", err)
			}
		}
		return run(name, args...)
	}
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
}

// TestUnitTextEscapes: legal special characters in the paths reach the
// service manager unchanged: XML-escaped in the plist, quoted with the
// specifier and variable signs doubled in the systemd unit.
func TestUnitTextEscapes(t *testing.T) {
	bin := `/opt/a&b <c>/her dsman%h$HOME"q\x`
	ph := `/Users/u/p&q home`
	s := &Supervisor{Home: "/h", PrivateHome: ph, Binary: bin, GOOS: "darwin"}
	text, err := s.UnitText()
	if err != nil {
		t.Fatal(err)
	}
	var plist struct {
		Dict struct {
			Strings []string `xml:"string"`
			Array   struct {
				Strings []string `xml:"string"`
			} `xml:"array"`
		} `xml:"dict"`
	}
	if err := xml.Unmarshal([]byte(text), &plist); err != nil {
		t.Fatalf("the plist is not valid XML: %v\n%s", err, text)
	}
	if args := plist.Dict.Array.Strings; len(args) != 5 || args[0] != bin || args[1] != "daemon" || args[2] != "run" || args[3] != "--private-home" || args[4] != ph {
		t.Fatalf("arguments %q", args)
	}
	if logs := plist.Dict.Strings; logs[len(logs)-1] != ph+"/daemon/daemon.log" {
		t.Fatalf("strings %q", logs)
	}
	s.GOOS = "linux"
	text, _ = s.UnitText()
	want := `ExecStart="/opt/a&b <c>/her dsman%%h$$HOME\"q\\x" daemon run --private-home "/Users/u/p&q home"`
	if !strings.Contains(text, want+"\n") {
		t.Fatalf("unit:\n%s\nwant %s", text, want)
	}
}

// TestInstallConvergesWhenLoaded: install run again with the agent loaded
// unloads it first (launchctl refuses a second bootstrap) and ends with
// the daemon answering; on Linux the running unit is restarted.
func TestInstallConvergesWhenLoaded(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, f, s := newSup(t, goos)
			h.stop()
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			f.calls = nil
			if v, err := s.Install(); err != nil || v != testVersion {
				t.Fatalf("second install: %q %v (calls %v)", v, err, f.calls)
			}
			if goos == "darwin" && (f.index("bootout") < 0 || f.index("bootout") > f.index("bootstrap")) {
				t.Fatalf("calls %v", f.calls)
			}
			if goos == "linux" && f.index("restart "+systemdUnit) < 0 {
				t.Fatalf("calls %v", f.calls)
			}
			// start on a loaded agent is not an error either.
			if err := s.Start(); err != nil {
				t.Fatalf("start when loaded: %v", err)
			}
		})
	}
}

// TestStaleUnitFileIsNotSupervision: an unloaded unit file beside a
// daemon started by hand does not pass for the supervisor: install
// refuses, and stop takes the manual path with its identity check.
func TestStaleUnitFileIsNotSupervision(t *testing.T) {
	h, _, s := newSup(t, "darwin")
	unaskable(t, h)
	_ = os.MkdirAll(filepath.Dir(s.UnitPath()), 0o755)
	_ = os.WriteFile(s.UnitPath(), []byte("old"), 0o644)
	if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "another daemon runs") {
		t.Fatalf("install: %v", err)
	}
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "cannot be checked") {
		t.Fatalf("stop: %v", err)
	}
	if !lockHeld(h.home) {
		t.Fatal("stopped without the identity check")
	}
}

// writeIdentity writes the daemon's identity record as daemon run does.
func writeIdentity(t *testing.T, ph string, pid int, exe string, start time.Time) {
	t.Helper()
	b, _ := encode(DaemonIdentity{PID: pid, Executable: exe, StartNS: start.UnixNano()})
	if err := os.WriteFile(identityPath(ph), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestManualStopChecksIdentity: a daemon started by hand is signalled
// only when the lock's pid runs herdsman daemon run as the command, from
// the executable its identity record names, with the record's start time,
// just before the lock; a missing record or any mismatch refuses and
// signals nothing.
func TestManualStopChecksIdentity(t *testing.T) {
	h, f, s := newSup(t, "linux")
	unaskable(t, h)
	l, _ := ReadAccountLock(h.home)
	lockAt := time.Unix(l.Start, 0)
	started := lockAt.Add(-300 * time.Millisecond)
	exe := s.Binary
	good := ProcID{Executable: exe, Args: []string{"herdsman", "daemon", "run", "--private-home", h.ph}, Start: started}
	s.Identity = func(int) (ProcID, error) { return good, nil }
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "no valid identity record") {
		t.Fatalf("no record: %v", err)
	}
	writeIdentity(t, h.ph, l.PID+1, exe, started)
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "does not match the identity record") {
		t.Fatalf("record of another pid: %v", err)
	}
	writeIdentity(t, h.ph, l.PID, exe, started)
	signalled := 0
	s.Signal = func(pid int, sig syscall.Signal) error {
		signalled++
		if pid != l.PID || sig != syscall.SIGTERM {
			t.Errorf("signal %d to %d", sig, pid)
		}
		h.stop()
		return nil
	}
	for _, p := range []ProcID{
		{Executable: exe, Args: []string{"/usr/bin/vim", "notes"}, Start: started},
		{Executable: "/usr/bin/python3", Args: []string{"/usr/bin/python3", "worker.py", "daemon", "run"}, Start: started},
		{Executable: "/usr/bin/python3", Args: []string{"herdsman", "daemon", "run"}, Start: started},
		{Executable: "", Args: good.Args, Start: started},
		{Executable: exe, Args: []string{"herdsman", "daemon", "status", "run"}, Start: started},
		{Executable: exe, Args: good.Args, Start: started.Add(2 * time.Second)},
		{Executable: exe, Args: []string{"herdsman", "message", "run"}, Start: started},
	} {
		s.Identity = func(int) (ProcID, error) { return p, nil }
		if err := s.Stop(); err == nil || !(strings.Contains(err.Error(), "does not match") || strings.Contains(err.Error(), "not this herdsman")) {
			t.Fatalf("%+v: %v", p, err)
		}
	}
	// The record and the process agree, but not with the lock's time.
	for _, at := range []time.Time{lockAt.Add(5 * time.Second), lockAt.Add(-2 * time.Minute)} {
		writeIdentity(t, h.ph, l.PID, exe, at)
		s.Identity = func(int) (ProcID, error) { return ProcID{Executable: exe, Args: good.Args, Start: at}, nil }
		if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "not the daemon that took it") {
			t.Fatalf("at %v: %v", at, err)
		}
	}
	writeIdentity(t, h.ph, l.PID, exe, started)
	if signalled != 0 || len(f.calls) == 0 {
		t.Fatalf("signalled %d", signalled)
	}
	s.Identity = func(int) (ProcID, error) { return good, nil }
	if err := s.Stop(); err != nil || signalled != 1 || lockHeld(h.home) {
		t.Fatalf("matching daemon: %v, signalled %d", err, signalled)
	}
}

// TestStopReportsManagerErrors: a failed disable, bootout or stop fails
// the command, so stop or uninstall never reports success while
// automatic restart may still be on; uninstall keeps the unit then.
func TestStopReportsManagerErrors(t *testing.T) {
	for _, c := range []struct{ goos, fail string }{{"darwin", "launchctl disable"}, {"darwin", "bootout"}, {"linux", "--user disable"}, {"linux", "--user stop"}} {
		t.Run(c.goos+" "+c.fail, func(t *testing.T) {
			h, f, s := newSup(t, c.goos)
			h.stop()
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			f.fail = map[string]error{c.fail: errors.New("manager refused")}
			if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "manager refused") {
				t.Fatalf("stop: %v", err)
			}
			if err := s.Uninstall(); err == nil || !s.Installed() {
				t.Fatalf("uninstall: %v", err)
			}
		})
	}
}

// TestLifecycleDeadline: a manager call that hangs is ended at the
// command's deadline, which covers the calls and the wait together.
func TestLifecycleDeadline(t *testing.T) {
	bin := t.TempDir()
	for _, name := range []string{"launchctl", "systemctl"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexec /bin/sleep 30\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	h, _, s := newSup(t, "darwin")
	h.stop()
	s.Run, s.Query = nil, nil
	s.Wait = 500 * time.Millisecond
	_ = os.MkdirAll(filepath.Dir(s.UnitPath()), 0o755)
	_ = os.WriteFile(s.UnitPath(), []byte("unit"), 0o644)
	start := time.Now()
	err := s.Stop()
	if err == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("stop: %v after %v", err, time.Since(start))
	}
}

// TestSupervisorUserDomain: every launchctl call targets the user's GUI
// domain, never the system domain (no root).
func TestSupervisorUserDomain(t *testing.T) {
	h, f, s := newSup(t, "darwin")
	h.stop()
	if _, err := s.Install(); err != nil {
		t.Fatal(err)
	}
	if err := s.Stop(); err != nil {
		t.Fatal(err)
	}
	want := "gui/" + strconv.Itoa(os.Getuid())
	for _, c := range f.calls {
		if strings.HasPrefix(c, "launchctl ") && !strings.Contains(c, want) {
			t.Fatalf("call outside %s: %s", want, c)
		}
	}
}

// TestSupervisorErrorPaths: every manager failure in install, start and
// restart is returned, a hello that never comes ends at the deadline, and
// an inactive or unreadable manager state reads as not loaded.
func TestSupervisorErrorPaths(t *testing.T) {
	t.Run("reinstall bootout fails", func(t *testing.T) {
		h, f, s := newSup(t, "darwin")
		h.stop()
		if _, err := s.Install(); err != nil {
			t.Fatal(err)
		}
		f.fail = map[string]error{"bootout": errors.New("manager refused")}
		if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "manager refused") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("reinstall lock stays held", func(t *testing.T) {
		h, f, s := newSup(t, "darwin")
		h.stop()
		if _, err := s.Install(); err != nil {
			t.Fatal(err)
		}
		run := f.run
		s.Run = func(name string, args ...string) error {
			if strings.Contains(strings.Join(args, " "), "bootout") {
				f.loaded = false // unloaded, but the daemon keeps the lock
				return nil
			}
			return run(name, args...)
		}
		s.Wait = 300 * time.Millisecond
		if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "still holds the account lock") {
			t.Fatalf("got %v", err)
		}
	})
	for _, c := range []struct{ goos, fail string }{{"darwin", "launchctl enable"}, {"linux", "daemon-reload"}, {"linux", "restart"}} {
		t.Run(c.goos+" "+c.fail, func(t *testing.T) {
			h, f, s := newSup(t, c.goos)
			h.stop()
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			f.fail = map[string]error{c.fail: errors.New("manager refused")}
			if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "manager refused") {
				t.Fatalf("install: %v", err)
			}
			if c.fail == "restart" {
				if _, err := s.Restart(); err == nil {
					t.Fatal("restart: no error")
				}
			}
		})
	}
	t.Run("no hello", func(t *testing.T) {
		h, _, s := newSup(t, "darwin")
		h.stop()
		s.Run = func(string, ...string) error { return nil } // bootstrap starts nothing
		s.Wait = 300 * time.Millisecond
		if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "no hello") {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("manager state unreadable", func(t *testing.T) {
		_, _, s := newSup(t, "linux")
		s.Query = func(string, ...string) (string, error) { return "ActiveState=active\n", nil }
		if loaded, pid, err := s.managed(); !loaded || pid != 0 || err != nil {
			t.Fatalf("no MainPID: %v %d %v", loaded, pid, err)
		}
	})
	t.Run("deadline without begin", func(t *testing.T) {
		s := &Supervisor{Wait: time.Minute}
		if r := s.remaining(); r <= 0 || r > time.Minute {
			t.Fatalf("%v", r)
		}
	})
}

// TestManualIdentityEdges: a lock that names no process is refused, the
// system's identity reader is used by default (this test process is not
// a daemon run, so it is refused), and restart stops on that refusal.
func TestManualIdentityEdges(t *testing.T) {
	h, _, s := newSup(t, "linux")
	unaskable(t, h)
	s.Identity = nil
	l, _ := ReadAccountLock(h.home)
	writeIdentity(t, h.ph, l.PID, "/x/herdsman", time.Unix(l.Start, 0))
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("default identity: %v", err)
	}
	if _, err := s.Restart(); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("restart: %v", err)
	}
	if !lockHeld(h.home) {
		t.Fatal("signalled")
	}
	// The lock file's content names pid 1 while the daemon holds it.
	b, _ := os.ReadFile(AccountLockPath(h.home))
	_ = os.WriteFile(AccountLockPath(h.home), []byte(strings.Replace(string(b), fmt.Sprintf(`"pid":%d`, os.Getpid()), `"pid":1`, 1)), 0o600)
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "names no process") {
		t.Fatalf("pid 1: %v", err)
	}
}

// TestLifecycleExecSuccess: a manager program that answers is run with
// its output read (the exec path of query and run).
func TestLifecycleExecSuccess(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "launchctl"), []byte("#!/bin/sh\necho 'pid = 4242'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	_, _, s := newSup(t, "darwin")
	// The product's own limit: macOS can take seconds to start a new script.
	s.Run, s.Query, s.Wait = nil, nil, 0
	s.begin()
	if loaded, pid, err := s.managed(); !loaded || pid != 4242 || err != nil {
		t.Fatalf("%v %d %v", loaded, pid, err)
	}
	if err := s.run("launchctl", "enable", s.service()); err != nil {
		t.Fatal(err)
	}
}

// TestSupervisorQueryErrorsAreNotManualState: a manager query that fails
// for any reason but a verified absent or inactive service fails every
// lifecycle command before any change or signal.
func TestSupervisorQueryErrorsAreNotManualState(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, f, s := newSup(t, goos)
			s.Query = func(string, ...string) (string, error) { return "", errors.New("manager access denied") }
			s.Identity = func(int) (ProcID, error) { return ProcID{}, errors.New("must not be asked") }
			f.calls = nil
			if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "manager access denied") {
				t.Fatalf("stop: %v", err)
			}
			if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "manager access denied") {
				t.Fatalf("install: %v", err)
			}
			if _, err := s.Restart(); err == nil || !strings.Contains(err.Error(), "manager access denied") {
				t.Fatalf("restart: %v", err)
			}
			if goos == "darwin" {
				if err := s.Start(); err == nil || !strings.Contains(err.Error(), "manager access denied") {
					t.Fatalf("start: %v", err)
				}
			}
			if len(f.calls) != 0 {
				t.Fatalf("a change before the state was known: %v", f.calls)
			}
			if !lockHeld(h.home) {
				t.Fatal("the daemon was stopped")
			}
			if goos == "linux" {
				s.Query = func(string, ...string) (string, error) { return "ActiveState=maintenance\n", nil }
				if _, _, err := s.managed(); err == nil {
					t.Fatal("an unknown state read as known")
				}
			}
		})
	}
}

// TestInstallRefusesLogPathFile: a file where the daemon's log folder
// belongs is refused before the unit is written or loaded.
func TestInstallRefusesLogPathFile(t *testing.T) {
	h, f, s := newSup(t, "darwin")
	h.stop()
	_ = os.RemoveAll(filepath.Join(h.ph, "daemon"))
	_ = os.WriteFile(filepath.Join(h.ph, "daemon"), nil, 0o600)
	f.calls = nil
	if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("got %v", err)
	}
	if f.index("bootstrap") >= 0 || s.Installed() {
		t.Fatalf("installed anyway: %v", f.calls)
	}
}

// TestManagerDeadlineIncludesInheritedPipes: a manager call whose child
// keeps the output pipe open past the deadline still ends at the deadline.
func TestManagerDeadlineIncludesInheritedPipes(t *testing.T) {
	script := filepath.Join(t.TempDir(), "manager")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n/bin/sleep 0.6 &\nwait\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &Supervisor{Wait: 30 * time.Millisecond}
	s.begin()
	start := time.Now()
	_, err := s.exec(script)
	if err == nil {
		t.Fatal("the fake manager did not time out")
	}
	if d := time.Since(start); d > 250*time.Millisecond {
		t.Fatalf("a 30 ms deadline waited %v for a child's pipe", d)
	}
}

// TestStartWithoutAnInstalledService: a daemon that was never installed cannot
// be started, and start says what to do instead of the manager's own error.
func TestStartWithoutAnInstalledService(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, f, s := newSup(t, goos)
			h.stop()
			s.Run = func(name string, args ...string) error {
				f.calls = append(f.calls, name+" "+strings.Join(args, " "))
				if slices.Contains(args, "bootstrap") || slices.Contains(args, "enable") && goos == "linux" {
					return errors.New("Input/output error")
				}
				return nil
			}
			f.calls = nil
			if err := s.Start(); err == nil || !strings.Contains(err.Error(), "not installed") || !strings.Contains(err.Error(), "herdsman daemon --private-home ") || !strings.Contains(err.Error(), " install") {
				t.Fatalf("start: %v", err)
			}
			if goos == "darwin" && (f.index("enable") >= 0 || f.index("bootstrap") >= 0) {
				t.Fatalf("changed something: %v", f.calls)
			}
		})
	}
}

// TestLifecycleWithoutASystemdSession: a daemon that a person started where no
// user manager runs, as in a container, can be stopped, and install writes no
// unit that nothing would read. With a unit there, the daemon can be the
// manager's of another session, so stop leaves it alone.
func TestLifecycleWithoutASystemdSession(t *testing.T) {
	none := errors.New("systemctl --user: exit status 1: Failed to connect to bus: No medium found")
	h, _, s := newSup(t, "linux")
	s.Query = func(string, ...string) (string, error) { return "", none }
	s.Run = func(string, ...string) error { return none }
	if err := s.Start(); err == nil || !strings.Contains(err.Error(), "another daemon runs") {
		t.Fatalf("start beside the daemon: %v", err)
	}
	if err := s.Uninstall(); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if lockHeld(h.home) {
		t.Fatal("the daemon still runs")
	}
	if err := s.Start(); err == nil || !strings.Contains(err.Error(), ".herdsman-private run") {
		t.Fatalf("start: %v", err)
	}
	if _, err := s.Install(); err == nil || !strings.Contains(err.Error(), ".herdsman-private run") || s.Installed() {
		t.Fatalf("install: %v, unit written: %v", err, s.Installed())
	}

	h, _, s = newSup(t, "linux")
	s.Query = func(string, ...string) (string, error) { return "", none }
	_ = os.MkdirAll(filepath.Dir(s.UnitPath()), 0o755)
	_ = os.WriteFile(s.UnitPath(), []byte("unit"), 0o644)
	if err := s.Stop(); err == nil || !strings.Contains(err.Error(), "could not be reached") || !lockHeld(h.home) {
		t.Fatalf("stop with a unit: %v", err)
	}
}

// TestStatusNamesInstallForAUnitOfAnotherHerdsman: after an upgrade, a restart
// can only help when the service file names the installed herdsman.
func TestStatusNamesInstallForAUnitOfAnotherHerdsman(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			h, _, s := newSup(t, goos)
			h.stop()
			if _, err := s.Install(); err != nil {
				t.Fatal(err)
			}
			status := func() string {
				var out, errb bytes.Buffer
				a := &AdminEnv{Getenv: func(string) string { return "" }, Stdout: &out, Stderr: &errb, Version: "1.0.1", Supervisor: s}
				if code := RunDaemon(a, []string{"status"}); code == 0 {
					t.Fatalf("status of an older daemon: %q", out.String())
				}
				return errb.String()
			}
			if got := status(); !strings.Contains(got, "herdsman daemon --private-home "+h.ph+" restart") {
				t.Errorf("the unit names this herdsman: %s", got)
			}
			s.Binary = "/usr/local/bin/herdsman-1.0.1"
			if got := status(); !strings.Contains(got, "/usr/local/bin/herdsman-1.0.1 daemon --private-home "+h.ph+" install") || !strings.Contains(got, "make an export") || strings.Contains(got, h.ph+" restart") {
				t.Errorf("the unit names another herdsman: %s", got)
			}
		})
	}
}

// launchctl kickstart -k returns only ten seconds after the daemon's last
// start, so a restart right after a start needs more than that.
func TestLaunchdHasTimeForItsPauseBetweenStarts(t *testing.T) {
	if got := (&Supervisor{GOOS: "darwin"}).wait(); got < 20*time.Second {
		t.Errorf("macOS: %s", got)
	}
	if got := (&Supervisor{GOOS: "linux"}).wait(); got != 10*time.Second {
		t.Errorf("Linux: %s", got)
	}
}
