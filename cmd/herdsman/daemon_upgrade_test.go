package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
)

// upgradeCase is an account of its own with two installed versions, each in
// its version's folder, and a link on PATH that leads to one of them, as a
// package manager keeps it.
type upgradeCase struct {
	t                *testing.T
	home, link       string
	oldFile, newFile string
	env              []string
}

func newUpgradeCase(t *testing.T) *upgradeCase {
	t.Helper()
	// A socket path is short: not under the test's own long folder.
	root, err := os.MkdirTemp("/tmp", "hdup")
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	u := &upgradeCase{t: t, home: filepath.Join(root, "h"), link: filepath.Join(root, "bin", "herdsman"),
		oldFile: filepath.Join(root, "v1", "herdsman"), newFile: filepath.Join(root, "v2", "herdsman")}
	managers, private := filepath.Join(root, "managers"), filepath.Join(root, "p")
	for _, dir := range []string{u.home, private, managers, filepath.Dir(u.link), filepath.Dir(u.oldFile), filepath.Dir(u.newFile)} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// The service managers know no herdsman unit. The real ones are never
	// asked: they answer for the account that runs the tests.
	for name, answer := range map[string]string{
		"launchctl": "echo 'Could not find service' >&2; exit 113",
		"systemctl": "echo ActiveState=inactive; echo MainPID=0",
	} {
		if err := os.WriteFile(filepath.Join(managers, name), []byte("#!/bin/sh\n"+answer+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{u.oldFile, u.newFile} {
		copyProgram(t, self, file)
	}
	u.env = []string{"HOME=" + u.home, "HERDSMAN_PRIVATE_HOME=" + private, "HERDSMAN_TEST_MAIN=1",
		"PATH=" + managers + ":" + filepath.Dir(u.link)}
	u.pointAt(u.oldFile)
	t.Cleanup(func() {
		if pid := u.pid(); pid > 1 && syscall.Kill(pid, 0) == nil {
			u.end(pid)
		}
	})
	return u
}

func copyProgram(t *testing.T, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// pointAt moves the link, as an upgrade does.
func (u *upgradeCase) pointAt(file string) {
	u.t.Helper()
	_ = os.Remove(u.link)
	if err := os.Symlink(file, u.link); err != nil {
		u.t.Fatal(err)
	}
}

// call runs `herdsman daemon <command>` of a version from the program at
// path, called by name.
func (u *upgradeCase) call(version, path, name, command string) (string, error) {
	cmd := &exec.Cmd{Path: path, Args: []string{name, "daemon", command},
		Env: append([]string{"HERDSMAN_TEST_VERSION=" + version}, u.env...), Dir: u.home}
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// restart is the command that a text of this account names. It has the folder,
// because a restart can start a daemon there.
func (u *upgradeCase) restart() string {
	return "herdsman daemon --private-home " + filepath.Join(filepath.Dir(u.home), "p") + " restart"
}

// pid is the daemon that holds this account's lock.
func (u *upgradeCase) pid() int {
	l, _ := daemon.ReadAccountLock(u.home)
	return l.PID
}

// end does what `kill <pid>` does, and waits until the process is gone.
func (u *upgradeCase) end(pid int) {
	u.t.Helper()
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		u.t.Fatal(err)
	}
	u.gone(pid)
}

// gone waits until the process is gone; its lock is free a little earlier.
func (u *upgradeCase) gone(pid int) {
	u.t.Helper()
	for range 200 {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	u.t.Fatalf("pid %d did not end", pid)
}

// The next version stops and restarts a daemon that the version before it
// started, whether through a link or from its own file, and also once that
// file is gone. Status sends the person there and ends nothing.
func TestDaemonRestartAfterUpgrade(t *testing.T) {
	for _, started := range []string{"through the link", "from its own file", "from a file since removed"} {
		for _, command := range []string{"restart", "stop", "uninstall"} {
			t.Run(started+"/"+command, func(t *testing.T) {
				u := newUpgradeCase(t)
				path, name := u.oldFile, u.oldFile
				if started == "through the link" {
					path, name = u.link, "herdsman"
				}
				if out, err := u.call("1.0.0", path, name, "restart"); err != nil {
					t.Fatalf("restart by the old version: %v\n%s", err, out)
				}
				before := u.pid()
				u.pointAt(u.newFile)
				if started == "from a file since removed" {
					if err := os.RemoveAll(filepath.Dir(u.oldFile)); err != nil {
						t.Fatal(err)
					}
				}
				out, err := u.call("1.0.1", u.link, "herdsman", "status")
				if err == nil || !strings.Contains(out, u.restart()) || strings.Contains(out, "kill") {
					t.Fatalf("status by the new version: %v\n%s", err, out)
				}
				if syscall.Kill(before, 0) != nil {
					t.Fatal("status ended the daemon")
				}
				if out, err := u.call("1.0.1", u.link, "herdsman", command); err != nil {
					t.Fatalf("%s by the new version: %v\n%s", command, err, out)
				}
				u.gone(before)
				if after, ok := daemon.ReadAccountLock(u.home); command == "restart" && (!ok || after.PID == before || after.Version != "1.0.1") {
					t.Fatalf("after the restart the account lock names %+v", after)
				}
			})
		}
	}
}

// A daemon in inspect mode does not stop when it is asked. Restart and stop of
// the next version then name its pid and the commands that work, and those do
// work.
func TestDaemonRestartRefusalLeadsOn(t *testing.T) {
	u := newUpgradeCase(t)
	inspect := &exec.Cmd{Path: u.oldFile, Args: []string{u.oldFile, "daemon", "run", "--inspect"},
		Env: append([]string{"HERDSMAN_TEST_VERSION=1.0.0"}, u.env...), Dir: u.home}
	if err := inspect.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = inspect.Wait() }()
	pid := inspect.Process.Pid
	t.Cleanup(func() { _ = inspect.Process.Kill() })
	u.pointAt(u.newFile)
	for range 200 {
		// It answers, so it holds the lock and serves its socket.
		if out, _ := u.call("1.0.1", u.link, "herdsman", "status"); u.pid() == pid && strings.Contains(out, "1.0.0") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, command := range []string{"restart", "stop"} {
		out, err := u.call("1.0.1", u.link, "herdsman", command)
		if err == nil {
			t.Fatalf("%s: no error\n%s", command, out)
		}
		for _, want := range []string{"inspect mode", fmt.Sprintf("ps -o lstart=,command= -p %d", pid), fmt.Sprintf("kill %d", pid), u.restart()} {
			if !strings.Contains(out, want) {
				t.Errorf("%s does not say %q:\n%s", command, want, out)
			}
		}
		if syscall.Kill(pid, 0) != nil {
			t.Fatalf("%s ended the daemon it refused", command)
		}
	}
	u.end(pid)
	if out, err := u.call("1.0.1", u.link, "herdsman", "restart"); err != nil {
		t.Fatalf("restart once the old daemon has ended: %v\n%s", err, out)
	}
}

// The path herdsman was called by is kept when it leads to the program that
// runs; any other gives the program's own file.
func TestCalledPath(t *testing.T) {
	self := executable()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link, other := filepath.Join(dir, "herdsman"), filepath.Join(dir, "other")
	if err := os.Symlink(self, link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	t.Chdir(dir)
	for name, want := range map[string]string{
		"herdsman": link, link: link, "./herdsman": link, self: self,
		"other": self, other: self, "missing": self, "": self,
	} {
		if got := calledPath(name); got != want {
			t.Errorf("called as %q: %s, want %s", name, got, want)
		}
	}
}
