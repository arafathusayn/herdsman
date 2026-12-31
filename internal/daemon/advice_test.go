package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// What the folder is decides before the service file does.
func TestTheAdviceForADaemonThatIsNotThere(t *testing.T) {
	const what = "the daemon is not running"
	for _, goos := range []string{"darwin", "linux"} {
		home := t.TempDir()
		t.Setenv("HOME", home)
		usual := filepath.Join(home, ".herdsman-private")
		advise := func(option string, env map[string]string) Advice {
			s := &Supervisor{Home: home, Binary: "/opt/herdsman", OnPath: "/opt/herdsman", GOOS: goos}
			s.Query = func(string, ...string) (string, error) {
				return "LoadState=loaded\nFragmentPath=" + s.UnitPath() + "\nDropInPaths=\nNeedDaemonReload=no\n", nil
			}
			a := &AdminEnv{Getenv: func(name string) string {
				if name == "HOME" {
					return home
				}
				return env[name]
			}, Supervisor: s}
			got := a.Advice(option)
			s.PrivateHome = got.dir.Root // As without a supervisor of a test.
			return got
		}
		private := func(folder string) map[string]string { return map[string]string{"HERDSMAN_PRIVATE_HOME": folder} }
		check := func(name string, a Advice, folder string, texts ...string) {
			t.Helper()
			t.Log(goos, name)
			says(t, a.Missing(what, SocketPath(folder), false), texts...)
		}
		check("the usual folder", advise("", nil), usual, what+". To install and start it: herdsman daemon --private-home "+usual+" install", "not", "private run")
		check("the usual folder, by option", advise(usual, nil), usual, "herdsman daemon --private-home "+usual+" install")
		check("the usual folder, by name", advise("", private(usual+"/")), usual, "herdsman daemon --private-home "+usual+"/ install")
		check("another folder", advise("", private("/srv/own")), "/srv/own", "To start it there: herdsman daemon --private-home /srv/own run", "with the same environment", "not", "install")
		check("another folder, by option", advise("/srv/own", private(usual)), "/srv/own", "herdsman daemon --private-home /srv/own run", "not", "install")
		check("another socket", advise("", private("/srv/own")), "/srv/other", what, "not", "herdsman")
		state := map[string]string{"HERDSMAN_STATE_DIR": "/srv/state"}
		check("a state folder", advise("", state), "/srv/state", ": HERDSMAN_STATE_DIR=/srv/state herdsman daemon run", "not", "install", "--private-home")
		s := &Supervisor{Home: home, PrivateHome: "/srv/state", Binary: "/opt/herdsman", GOOS: goos}
		text, err := s.UnitText()
		if err != nil {
			t.Fatal(err)
		}
		writeUnit(t, s, text)
		check("a state folder with a service file", advise("", state), "/srv/state", "herdsman daemon run", "not", "daemon start")
		check("another folder with its own file", advise("", private("/srv/state")), "/srv/state", "herdsman daemon --private-home /srv/state start", "not", "state run")
		none := advise("", map[string]string{"HERDSMAN_STATE_DIR": "relative"})
		check("a folder that is not known", none, "relative", what, "not", "herdsman")
		if got := none.Look(what); got != what {
			t.Errorf("it is not known where to look: %s", got)
		}
		if status, start, note := none.Commands(); status+start+note != "" {
			t.Errorf("commands for no folder: %q %q %q", status, start, note)
		}
		if status, start, note := advise("", state).Commands(); status != "HERDSMAN_STATE_DIR=/srv/state herdsman daemon status" || start != "HERDSMAN_STATE_DIR=/srv/state herdsman daemon run" || !strings.Contains(note, "a terminal of its own") {
			t.Errorf("commands for a state folder: %q %q %q", status, start, note)
		}
	}
}

// While a daemon of another folder runs, no start and no install can do anything.
func TestTheAdviceWhileAnotherFolderHasTheDaemon(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		c.start()
		c.s.PrivateHome, c.s.Plain = "/srv/own", "/srv/own"
		said := func(folder, option string) string {
			a := &AdminEnv{Getenv: func(name string) string {
				return map[string]string{"HOME": c.s.Home, "HERDSMAN_PRIVATE_HOME": folder}[name]
			}, Supervisor: c.s}
			return a.Advice(option).Missing("the daemon is not running", SocketPath("/srv/own"), false)
		}
		uses := "But the running daemon uses " + c.ph + ". Look at it with: herdsman daemon "
		says(t, said("/srv/own", ""), uses+"--private-home "+shellWord(c.ph)+" status", "not", "install", "daemon start", "daemon run")
		says(t, said(c.ph, "/srv/own"), uses+"--private-home "+shellWord(c.ph)+" status", "not", "/srv/own", "install")
		c.stop()
		holdLock(t, AccountLockPath(c.home), "half a record")
		says(t, said("/srv/own", ""), "its record is refused", "inspect "+AccountLockPath(c.home), "not", "herdsman daemon ", ": .")
		if len(c.f.calls) != 0 {
			t.Errorf("the service manager was asked: %q", c.f.calls)
		}
	})
}

// Only the text of a refusal is for a person. What a program reads stays.
func TestAnExplainedRefusalKeepsTheRest(t *testing.T) {
	c := newEnsureCase(t, "linux")
	for name, k := range map[string]struct {
		err  *APIError
		look bool
	}{
		"an older daemon":     {ClientCheck("1.0.0", Hello{DaemonVersion: "0.9.0"}), true},
		"a malformed version": {ClientCheck("1.0.0", Hello{DaemonVersion: "x"}), true},
		"an unreadable hello": {Errf("version_malformed", "the daemon's hello is not readable"), true},
		"an older client":     {ClientCheck("1.0.0", Hello{DaemonVersion: "2.0.0"}), false},
		"a busy route":        {Errf("busy", "route r is degraded after repeated failures; restart the daemon"), false},
	} {
		before := *k.err
		got := c.advice().explained(k.err)
		if *k.err != before {
			t.Errorf("%s: the error itself is another one: %+v", name, k.err)
		}
		if strings.Contains(before.Message, "herdsman daemon ") && strings.Contains(before.Message, "restart") || strings.Contains(before.Message, "older") != strings.HasPrefix(name, "an older") {
			t.Errorf("%s: %s", name, before.Message)
		}
		if strings.HasSuffix(got.Message, ". Look at the daemon with: herdsman daemon status") != k.look || strings.Contains(got.Message, "..") || !k.look && got.Message != before.Message {
			t.Errorf("%s: %s", name, got.Message)
		}
		if got.Message = before.Message; *got != before {
			t.Errorf("%s: %+v, want %+v", name, got, before)
		}
	}
}

// Every command of `herdsman daemon` that asks the daemon says it alike, once. status does not
// send anybody to itself.
func TestTheDaemonCommandsExplainAFailure(t *testing.T) {
	onBoth(t, func(t *testing.T, c *ensureCase) {
		run := func(args ...string) (string, string, int) {
			var out, errs bytes.Buffer
			a := &AdminEnv{Getenv: func(name string) string {
				return map[string]string{"HOME": c.s.Home, "HERDSMAN_PRIVATE_HOME": "/srv/usual"}[name]
			}, Stdout: &out, Stderr: &errs, Version: testVersion, Supervisor: c.s}
			code := RunDaemon(a, append([]string{"--json", "--private-home", c.ph}, args...))
			return out.String(), errs.String(), code
		}
		command := "herdsman daemon --private-home " + shellWord(c.ph)
		out, errs, code := run("ops", "list")
		says(t, errs, "the daemon is not running (socket "+SocketPath(c.ph)+")", command+" install", "not", "daemon start")
		if says(t, out, `"daemon_down"`, command+" install"); code != 75 {
			t.Errorf("exit %d", code)
		}
		c.answersAs(older)
		out, errs, code = run("ops", "list")
		says(t, errs, "is older than this client", command+" status", "not", "restart")
		if says(t, out, `"version_mismatch"`, `"update":"daemon"`, command+" status"); code != 2 || strings.Count(errs, " status") != 1 {
			t.Errorf("exit %d: %s", code, errs)
		}
		if _, errs, _ = run("status"); strings.Contains(errs, " status") {
			t.Errorf("status: %s", errs)
		}
	})
}

// A daemon that does not say its version is not called older, and a wait stays what it was.
func TestTheMessageCommandsExplainAnotherVersion(t *testing.T) {
	ph := fakeDaemonWithout(t)
	env := map[string]string{"HOME": t.TempDir(), "HERDSMAN_PRIVATE_HOME": ph, "HERDSMAN_ROUTE": "r", "HERDSMAN_NAME": "me"}
	look := "Look at the daemon with: /opt/herdsman daemon --private-home " + ph + " status"
	run := func(asJSON bool, args ...string) (string, string, int) {
		return runFake(t, &MessageEnv{Executable: "/opt/herdsman", JSON: asJSON}, env, 20*time.Second, args...)
	}
	out, _, code := run(false, "wait")
	if line, _ := strings.CutSuffix(out, "\n"); code != 1 || !strings.HasPrefix(line, "HEALTH version-mismatch: ") || !strings.HasSuffix(line, look) || strings.Contains(line, "\n") || strings.Contains(line, "is older") {
		t.Errorf("wait: %d, %q", code, out)
	}
	out, _, code = run(true, "wait")
	var health struct {
		Type, Reason string
		Flags        []string
	}
	if err := json.Unmarshal([]byte(out), &health); err != nil || code != 1 || health.Type != "health" || strings.Join(health.Flags, " ") != "version-mismatch" || !strings.HasSuffix(health.Reason, look) {
		t.Errorf("wait --json: %d, %v, %q", code, err, out)
	}
	out, errs, code := run(true, "read")
	if code != 2 || !strings.HasSuffix(errs, look+"\n") || !strings.Contains(out, look) || !strings.Contains(out, `"code":"version_mismatch"`) || !strings.Contains(out, `"update":"daemon"`) {
		t.Errorf("read: %d, %q, %q", code, out, errs)
	}
}

// A refused connection is a daemon that is not there; one without an answer can be there.
func TestTheMessageCommandsExplainADaemonThatDoesNotAnswer(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".herdsman-private", "daemon"), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]struct {
		err  error
		says []string
	}{
		"not there": {&DownError{Err: &rpc.NotRunningError{Socket: SocketPath(filepath.Join(home, ".herdsman-private")), Err: os.ErrNotExist}}, []string{"make an export with it, because this one can convert its data for good. To install and start it: /opt/herdsman daemon --private-home " + filepath.Join(home, ".herdsman-private") + " install", "not", "daemon start"}},
		"no answer": {&DownError{Err: context.DeadlineExceeded}, []string{"does not answer", "/opt/herdsman daemon status", "not", "install", "start"}},
	} {
		var errs bytes.Buffer
		e := &MessageEnv{Getenv: func(name string) string {
			return map[string]string{"HOME": home}[name]
		}, Stdout: io.Discard, Stderr: &errs, Executable: "/opt/herdsman"}
		t.Setenv("HOME", home)
		t.Log(name)
		if code := e.fail("read", k.err); code != 75 {
			t.Errorf("exit %d", code)
		}
		says(t, errs.String(), k.says...)
	}
}
