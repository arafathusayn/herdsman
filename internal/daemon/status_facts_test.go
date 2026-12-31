package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// status is `herdsman daemon status` for this folder, which the variable env names.
func (c *ensureCase) status(env string, args ...string) (string, string, int) {
	var out, errs bytes.Buffer
	a := &AdminEnv{Getenv: func(name string) string {
		return map[string]string{"HOME": c.s.Home, env: c.ph}[name]
	}, Stdout: &out, Stderr: &errs, Version: testVersion, Supervisor: c.s}
	code := RunDaemon(a, append(args, "status"))
	return out.String(), errs.String(), code
}

// What status says is about the daemon that answered, however it got its folder. The record of
// the account can be about another one, or about one that has ended.
func TestStatusTellsOfTheDaemonThatAnswered(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		socket := SocketPath(c.ph)
		known := fmt.Sprintf(" version %s pid %d socket %s\n", testVersion, os.Getpid(), socket)
		ended := func(home string) {
			t.Helper()
			if err := os.WriteFile(AccountLockPath(home), []byte(lockRecord(1871, "/srv/another")), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		ended(c.home)
		c.underAnotherLock()
		out, errs, _ := c.status("HERDSMAN_PRIVATE_HOME")
		if !strings.HasSuffix(strings.SplitAfter(out, "\n")[0], known) {
			t.Errorf("the folder by its name: %q %q", out, errs)
		}
		c.stop()
		c.cfg.Home = c.home
		c.start()
		ended(c.ph)
		if out, errs, _ = c.status("HERDSMAN_STATE_DIR"); !strings.HasSuffix(strings.SplitAfter(out, "\n")[0], known) {
			t.Errorf("a state folder: %q %q", out, errs)
		}

		// A record that is not about this answer says nothing about the process.
		for name, record := range map[string]string{
			"half a record":   `{"pid":`,
			"another version": strings.Replace(lockRecord(os.Getpid(), c.ph), "1.0.0", older, 1),
			"another folder":  strings.Replace(lockRecord(os.Getpid(), "/srv/another"), "1.0.0", testVersion, 1),
		} {
			if err := os.WriteFile(filepath.Join(c.ph, stateLockName), []byte(record), 0o600); err != nil {
				t.Fatal(err)
			}
			out, _, _ = c.status("HERDSMAN_PRIVATE_HOME")
			if says(t, out, " version "+testVersion+" socket "+socket+"\n", "not", " pid "); t.Failed() {
				t.Fatal(name)
			}
			out, _, _ = c.status("HERDSMAN_PRIVATE_HOME", "--json")
			var got struct{ Daemon map[string]any }
			if err := json.Unmarshal([]byte(out), &got); err != nil {
				t.Fatal(err)
			}
			if d := got.Daemon; len(d) != 5 || d["pid"] != 0.0 || d["start"] != 0.0 || d["version"] != testVersion || d["socket"] != socket || d["private_home"] != c.ph {
				t.Errorf("%s: %v", name, d)
			}
		}
	})
}

// An older daemon that no restart can end gets its own version, and no word about a service file
// that is not there.
func TestStatusOfAnOlderDaemonWithoutAService(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		if err := os.WriteFile(AccountLockPath(c.home), []byte(lockRecord(1871, "/srv/another")), 0o600); err != nil {
			t.Fatal(err)
		}
		c.cfg.Version = older
		c.underAnotherLock()
		_, errs, code := c.status("HERDSMAN_PRIVATE_HOME")
		says(t, errs, "The herdsman daemon ("+older+") is older than this client ("+testVersion+"). Let running work finish", "make an export", "end the daemon where it was started", "not", "service file", "restart", "install", " stop")
		if code != 2 {
			t.Errorf("exit %d", code)
		}
		writeUnit(t, c.s, "[Service]\nExecStart=/bin/true\n")
		_, errs, _ = c.status("HERDSMAN_PRIVATE_HOME")
		says(t, errs, "("+older+")", "The service file "+c.s.UnitPath()+" does not surely run", "not", "daemon restart", "daemon install")
	})
}

// A daemon that does not tell its version is not called older.
func TestStatusOfAnUnknownVersion(t *testing.T) {
	c := newEnsureCase(t, "linux")
	c.ph = fakeDaemonWithout(t)
	c.s.PrivateHome = c.ph
	_, errs, code := c.status("HERDSMAN_STATE_DIR")
	says(t, errs, "its version is not known", "not", "is older", "()")
	if code != 2 {
		t.Errorf("exit %d", code)
	}
}

// The previews of 0.7 wrote the versioned folder of their program into the service file. An
// upgrade takes that folder away, so only an install brings the new program into the service.
func TestAServiceFileWithAVersionedFolder(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		now := c.s.Binary
		c.s.Binary, c.s.Version, c.cfg.Version = "/opt/homebrew/Caskroom/herdsman@preview/0.7.0-rc.8/herdsman", older, older
		if _, err := c.s.Install(); err != nil {
			t.Fatal(err)
		}
		c.s.Binary, c.s.Version = now, testVersion
		install := []string{"herdsman daemon install", "It replaces the service file " + c.s.UnitPath(), "not", "daemon restart", "daemon start"}
		_, errs, code := c.status("HERDSMAN_PRIVATE_HOME")
		if says(t, errs, append([]string{"(" + older + ") is older", "make an export"}, install...)...); code != 2 {
			t.Errorf("exit %d", code)
		}
		if err := c.s.Stop(); err != nil {
			t.Fatal(err)
		}
		says(t, c.advice().Missing("the daemon is not running", SocketPath(c.ph), false), append([]string{"The service file is for another program, /opt/homebrew/Caskroom/herdsman@preview/0.7.0-rc.8/herdsman"}, install...)...)
		c.cfg.Version = testVersion
		if _, err := c.s.Install(); err != nil {
			t.Fatal(err)
		}
		says(t, c.unit(), now, "not", "Caskroom")
		if out, errs, _ := c.status("HERDSMAN_PRIVATE_HOME"); !strings.Contains(out, " version "+testVersion+" pid ") {
			t.Errorf("after the install: %q %q", out, errs)
		}
	})
}

// daemon is `herdsman daemon` for this folder.
func (c *ensureCase) daemon(args ...string) (string, string, int) {
	var out, errs bytes.Buffer
	a := &AdminEnv{Getenv: func(name string) string {
		return map[string]string{"HOME": c.s.Home, "HERDSMAN_PRIVATE_HOME": c.ph}[name]
	}, Stdout: &out, Stderr: &errs, Version: testVersion, Supervisor: c.s, statusLimit: c.limit}
	code := RunDaemon(a, args)
	return out.String(), errs.String(), code
}

// A daemon that takes the call and never answers is there, so status does not say that it is
// down, and does not send anybody to status.
func TestStatusOfADaemonThatNeverAnswers(t *testing.T) {
	c := newEnsureCase(t, "linux")
	if err := os.MkdirAll(filepath.Dir(SocketPath(c.ph)), 0o700); err != nil {
		t.Fatal(err)
	}
	silent, err := net.Listen("unix", SocketPath(c.ph))
	if err != nil {
		t.Fatal(err)
	}
	c.limit = 300 * time.Millisecond
	began := time.Now()
	out, errs, code := c.daemon("status")
	if code != 75 || out != "" || time.Since(began) > 5*time.Second {
		t.Errorf("exit %d after %s: %q", code, time.Since(began), out)
	}
	says(t, errs, "does not answer", "longer than 300ms", "not", "daemon down", "is not running", "herdsman daemon status", "daemon start", "restart", "deadline")
	out, _, code = c.daemon("--json", "status")
	if says(t, out, `"code":"daemon_down"`, "longer than 300ms", "not", `"status":"down"`); code != 75 {
		t.Errorf("exit %d", code)
	}
	_ = silent.Close() // It takes the socket with it.
	if out, _, code = c.daemon("status"); code != 1 || out != "daemon down\n" {
		t.Errorf("no socket: exit %d, %q", code, out)
	}
	dead, err := net.ListenUnix("unix", &net.UnixAddr{Name: SocketPath(c.ph)})
	if err != nil {
		t.Fatal(err)
	}
	dead.SetUnlinkOnClose(false)
	_ = dead.Close()
	if out, _, code = c.daemon("--json", "status"); code != 1 || out != `{"status":"down"}`+"\n" {
		t.Errorf("a socket that refuses: exit %d, %q", code, out)
	}
}
