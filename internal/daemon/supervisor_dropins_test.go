package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// abort is what a distribution ships for every service of a user.
const abort = "# A service that does not end in time leaves a core dump.\n[Service]\nTimeoutStopFailureMode=abort\n"

// aDropIn writes a drop-in with this text to a folder below root, and returns its path.
func aDropIn(t *testing.T, root, folder, text string) string {
	t.Helper()
	path := filepath.Join(root, folder, "10-timeout-abort.conf")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The folders are the ones that only root writes to, each by its full name.
func TestTheFoldersOfUnitsForEveryUser(t *testing.T) {
	want := []string{"/usr/lib/systemd/user", "/lib/systemd/user", "/usr/local/lib/systemd/user", "/etc/systemd/user", "/run/systemd/user"}
	if !slices.Equal(systemUnitRoots, want) {
		t.Errorf("got %q", systemUnitRoots)
	}
	// Without folders of a test the system's count, and this one is not among them.
	path := aDropIn(t, t.TempDir(), "service.d", abort)
	if (&Supervisor{}).harmless(path) || !(&Supervisor{UnitRoots: []string{filepath.Dir(filepath.Dir(path))}}).harmless(path) {
		t.Error("the folders of the system are not the ones that count")
	}
}

// Only a drop-in for every service, in a folder of the system, is taken.
func TestWhereADropInMayBe(t *testing.T) {
	for name, k := range map[string]struct {
		path func(t *testing.T, root, other string) string
		good bool
	}{
		"for every service": {func(t *testing.T, root, _ string) string { return aDropIn(t, root, "service.d", abort) }, true},
		"for this service":  {func(t *testing.T, root, _ string) string { return aDropIn(t, root, "herdsman-daemon.service.d", abort) }, false},
		"for a prefix":      {func(t *testing.T, root, _ string) string { return aDropIn(t, root, "herdsman-.service.d", abort) }, false},
		"for a target":      {func(t *testing.T, root, _ string) string { return aDropIn(t, root, "target.d", abort) }, false},
		"in a folder below": {func(t *testing.T, root, _ string) string { return aDropIn(t, root, "service.d/more", abort) }, false},
		"beside the folder": {func(t *testing.T, root, _ string) string { return aDropIn(t, root, "", abort) }, false},
		"in a user's folder": {func(t *testing.T, _, other string) string {
			return aDropIn(t, other, ".config/systemd/user/service.d", abort)
		}, false},
		"by a way round": {func(t *testing.T, root, _ string) string {
			aDropIn(t, root, "service.d", abort)
			return root + "/service.d/../service.d/10-timeout-abort.conf"
		}, false},
		"not a .conf": {func(t *testing.T, root, _ string) string {
			path := aDropIn(t, root, "service.d", abort)
			if err := os.Rename(path, path+".old"); err != nil {
				t.Fatal(err)
			}
			return path + ".old"
		}, false},
		"not there": {func(_ *testing.T, root, _ string) string { return root + "/service.d/none.conf" }, false},
		"a folder": {func(t *testing.T, root, _ string) string {
			path := root + "/service.d/a.conf"
			if err := os.MkdirAll(path, 0o755); err != nil {
				t.Fatal(err)
			}
			return path
		}, false},
		"a link that stays inside": {func(t *testing.T, root, _ string) string {
			return linkTo(t, aDropIn(t, root, "service.d", abort), root+"/service.d/20.conf")
		}, true},
		"a link that leads outside": {func(t *testing.T, root, other string) string {
			_ = aDropIn(t, root, "service.d", abort)
			return linkTo(t, aDropIn(t, other, "service.d", abort), root+"/service.d/20.conf")
		}, false},
		"a link to another folder of units": {func(t *testing.T, root, _ string) string {
			_ = aDropIn(t, root, "service.d", abort)
			return linkTo(t, aDropIn(t, root, "herdsman-daemon.service.d", abort), root+"/service.d/20.conf")
		}, false},
		"a link to it for this service": {func(t *testing.T, root, _ string) string {
			_ = aDropIn(t, root, "herdsman-daemon.service.d", abort)
			return linkTo(t, aDropIn(t, root, "service.d", abort), root+"/herdsman-daemon.service.d/20.conf")
		}, false},
		"a link to it from outside": {func(t *testing.T, root, other string) string {
			_ = aDropIn(t, other, "service.d", abort)
			return linkTo(t, aDropIn(t, root, "service.d", abort), other+"/service.d/20.conf")
		}, false},
		"unreadable": {func(t *testing.T, root, _ string) string {
			if os.Getuid() == 0 {
				t.Skip("root reads every file")
			}
			path := aDropIn(t, root, "service.d", abort)
			if err := os.Chmod(path, 0); err != nil {
				t.Fatal(err)
			}
			return path
		}, false},
		"longer than a few timeouts": {func(t *testing.T, root, _ string) string {
			return aDropIn(t, root, "service.d", abort+strings.Repeat("#\n", maxDropIn/2))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			// The folder of the units is itself behind a link, as /lib is.
			real, other := t.TempDir(), t.TempDir()
			root := linkTo(t, real, filepath.Join(t.TempDir(), "lib"))
			s := &Supervisor{UnitRoots: []string{"/none", root}}
			if path := k.path(t, root, other); s.harmless(path) != k.good {
				t.Errorf("%s: want %v", path, k.good)
			}
		})
	}
}

func linkTo(t *testing.T, target, name string) string {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Fatal(err)
	}
	return name
}

// Every drop-in of the list has to be harmless, at every place, and the list has to be clear.
func TestEveryDropInOfTheListCounts(t *testing.T) {
	root := t.TempDir()
	s := &Supervisor{UnitRoots: []string{root}}
	good := aDropIn(t, root, "service.d", abort)
	also := linkTo(t, good, root+"/service.d/20.conf")
	bad := aDropIn(t, root, "herdsman-daemon.service.d", abort)
	blank := filepath.Join(root, "service.d", "a b.conf")
	if err := os.WriteFile(blank, []byte(abort), 0o644); err != nil {
		t.Fatal(err)
	}
	for list, want := range map[string]bool{
		"": true, good: true, good + " " + also: true,
		good + " " + bad: false, bad + " " + good: false, good + " " + bad + " " + also: false,
		`"` + good + `"`: false, "'" + good + "'": false, good + ` "` + blank + `"`: false, blank: false,
		strings.Replace(blank, " ", `\x20`, 1): false, strings.Replace(blank, " ", `\ `, 1): false,
		good + "  " + also: false, " " + good: false, good + " ": false, " ": false,
		good + "\t" + also: false, good + "\x1b": false, good + "\x7f": false,
	} {
		if got := s.harmless(list); got != want {
			t.Errorf("%q is harmless: %v", list, got)
		}
	}

	// A quote or a backslash refuses the list also when a file really has that name.
	for _, sign := range []string{`"`, "'", `\`, "\x7f", "\x1b"} {
		path := filepath.Join(root, "service.d", "a"+sign+".conf")
		if err := os.WriteFile(path, []byte(abort), 0o644); err != nil {
			t.Fatal(err)
		}
		if s.harmless(path) {
			t.Errorf("%q is harmless", path)
		}
	}
}

// A drop-in is taken only when every line of it is a comment, the section or a timeout.
func TestWhatADropInMaySet(t *testing.T) {
	good := map[string]string{
		"what Fedora ships": abort, "empty": "", "only comments": "# a\n; b\n\n",
		"blanks":             "  [Service]\t\n\tTimeoutStopSec = 45s \n",
		"no line end":        "[Service]\nTimeoutStopSec=45s",
		"an empty value":     "[Service]\nTimeoutStopSec=\n",
		"section twice":      "[Service]\nTimeoutSec=1min\n[Service]\nTimeoutSec=2min\n",
		"every timeout":      "[Service]\nTimeoutStartSec=1\nTimeoutStopSec=1\nTimeoutAbortSec=1\nTimeoutSec=1\nTimeoutStartFailureMode=kill\nTimeoutStopFailureMode=kill\n",
		"a sign in a remark": "# TimeoutStopSec=1 \"x\" 'y'\n[Service]\n",
	}
	for name, text := range good {
		if !setsOnlyTimeouts(text) {
			t.Errorf("%s: %q is refused", name, text)
		}
	}
	bad := map[string]string{
		"no section": "TimeoutStopSec=1\n", "another section": "[Unit]\nTimeoutStopSec=1\n", "a second section": abort + "[Install]\n",
		"no setting": "[Service]\nTimeoutStopSec\n", "another case": "[Service]\ntimeoutstopsec=1\n", "a longer name": "[Service]\nTimeoutStopSecs=1\n",
		"a line that goes on": "[Service]\nTimeoutStopSec=1\\\nExecStart=/bin/x\n", "a remark that goes on": "# a\\\n[Service]\n",
		"a return": "[Service]\rExecStart=/bin/x\n", "a return at the end": "[Service]\r\nTimeoutStopSec=1\r\n", "a zero": "[Service]\n#\x00\n",
		"after a remark": "# a\n[Service]\n# b\nUser=x\n",
	}
	for _, setting := range []string{
		"ExecStart=", "ExecStartPre=/bin/x", "Environment=HOME=/srv", "EnvironmentFile=/x", "User=x", "WorkingDirectory=/", "Restart=no",
		"RuntimeMaxSec=1", "WatchdogSec=1", "KillMode=none", "StandardError=null", "ProtectHome=yes", "Type=oneshot", "MemoryMax=1", "Slice=x.slice", "TimeoutIdleSec=1",
	} {
		bad[setting] = abort + setting + "\n"
	}
	for name, text := range bad {
		if setsOnlyTimeouts(text) {
			t.Errorf("%s: %q is taken", name, text)
		}
	}
}

// systemdSays lets systemd name these drop-ins, from the beginning or only after the reload.
func (c *ensureCase) systemdSays(dropIns string, late bool) {
	reloaded := false
	c.s.Run = func(name string, args ...string) error {
		reloaded = reloaded || slices.Contains(args, "daemon-reload")
		return c.f.run(name, args...)
	}
	c.s.Query = func(name string, args ...string) (string, error) {
		out, err := c.f.query(name, args...)
		if !late || reloaded {
			out = strings.Replace(out, "DropInPaths=\n", "DropInPaths="+dropIns+"\n", 1)
		}
		return out, err
	}
}

// The rule is the same before the file is made and after systemd has read it.
func TestEnsureJudgesTheDropIns(t *testing.T) {
	const own = "ExecStart=\nExecStart=/bin/other\n"
	for name, k := range map[string]struct {
		text, folder string
		good         bool
	}{
		"a timeout for every service": {abort, "service.d", true},
		"more for every service":      {abort + own, "service.d", false},
		"a timeout for this service":  {abort, "herdsman-daemon.service.d", false},
	} {
		for _, late := range []bool{false, true} {
			for _, installed := range []bool{false, true} {
				t.Run(name+map[bool]string{true: ", late"}[late]+map[bool]string{true: ", installed"}[installed], func(t *testing.T) {
					c := newEnsureCase(t, "linux")
					if installed {
						c.stopped()
					}
					root := t.TempDir()
					c.s.UnitRoots = []string{root}
					path := aDropIn(t, root, k.folder, k.text)
					c.systemdSays(path, late)
					err := c.ensure()
					if k.good {
						if err != nil || c.starts() != 1 || c.said != "" {
							t.Errorf("got %v after %v, and it says %q", err, c.f.calls, c.said)
						}
						return
					}
					next := exportFirst + ". To install and start it: herdsman daemon --private-home " + c.ph + " install"
					if installed || late {
						next = "To start it with the service file that is there: herdsman daemon start"
					}
					if k.text != abort { // It can name another program or folder.
						next = "Look at the daemon with: herdsman daemon status"
					}
					if err == nil || !strings.Contains(err.Error(), path) || !strings.HasSuffix(err.Error(), "look at it with: systemctl --user cat herdsman-daemon.service. "+next) {
						t.Errorf("got %v", err)
					}
					if c.starts() != 0 || exists(c.s.UnitPath()) != (installed || late) {
						t.Errorf("the file is there: %v, after %v", exists(c.s.UnitPath()), c.f.calls)
					}
					want := didNothing
					if late && !installed {
						want = "this command made the service file " + c.s.UnitPath() + ", which stays. It did not enable or start the service"
					}
					if c.said != want {
						t.Errorf("it says %q", c.said)
					}
				})
			}
		}
	}
}

// The answer is judged as systemd gives it: a blank too many makes it unclear.
func TestEnsureJudgesTheListOfDropInsAsItIs(t *testing.T) {
	for _, late := range []bool{false, true} {
		c := newEnsureCase(t, "linux")
		root := t.TempDir()
		c.s.UnitRoots = []string{root}
		path := aDropIn(t, root, "service.d", abort)
		c.systemdSays(path+" ", late)
		if err := c.ensure(); err == nil || !strings.Contains(err.Error(), `the drop-ins "`+path+` "`) || c.starts() != 0 {
			t.Errorf("late %v: got %v after %v", late, err, c.f.calls)
		}
	}
}

// What install refuses too gets no advice to install.
func TestEnsureSaysWhatHelpsWithAFileThatIsNoFile(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		dir := filepath.Dir(c.s.UnitPath())
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		own := filepath.Join(c.dir, "own")
		if err := os.WriteFile(own, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for target, says := range map[string]string{own: "is not a regular file", os.DevNull: "systemctl --user unmask herdsman-daemon.service"} {
			if target == os.DevNull && c.s.goos() == "darwin" {
				says = "is not a regular file" // launchd knows no mask.
			}
			linkTo(t, target, c.s.UnitPath())
			err := c.ensure()
			if err == nil || !strings.Contains(err.Error(), says) || strings.Contains(err.Error(), "install replaces") || says == "is not a regular file" && !strings.Contains(err.Error(), " install refuses it too") {
				t.Errorf("a link to %s: %v", target, err)
			}
			if _, installErr := c.s.Install(); installErr == nil {
				t.Errorf("a link to %s: install takes it", target)
			}
			if to, err := os.Readlink(c.s.UnitPath()); err != nil || to != target {
				t.Errorf("the link is now %q, %v", to, err)
			}
			if err := os.Remove(c.s.UnitPath()); err != nil {
				t.Fatal(err)
			}
		}
	})
	// A mask for this session alone is in another folder, and an older systemd does not say so.
	c := newEnsureCase(t, "linux")
	c.s.Query = func(name string, args ...string) (string, error) {
		if slices.Contains(args, "LoadState") {
			return "LoadState=masked\nFragmentPath=/run/user/1/systemd/user/herdsman-daemon.service\nDropInPaths=\nNeedDaemonReload=no\n", nil
		}
		return c.f.query(name, args...)
	}
	if err := c.ensure(); err == nil || !strings.Contains(err.Error(), "systemctl --user unmask --runtime herdsman-daemon.service") || strings.Contains(err.Error(), "herdsman daemon") {
		t.Errorf("got %v", err)
	}
}
