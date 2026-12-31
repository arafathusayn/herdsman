package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/agenttest"
	"github.com/arafathusayn/herdsman/internal/daemon/store"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

var errNoDaemon = &rpc.NotRunningError{Socket: "/srv/daemon.sock", Err: os.ErrNotExist}

// loginDesk stands for the daemon and for what starts it. It notes each call.
type loginDesk struct {
	daemonv1beta1.CloudLinkService // nil: only the methods below are called
	calls                          []string
	hello, ensure, begin, finish   error
	asked                          error // of whoami and logout; nil stands for errNoDaemon
	during                         func(ctx context.Context)
	deadline                       time.Time // of BeginLogin
}

func (d *loginDesk) BeginLogin(ctx context.Context, _ *daemonv1beta1.BeginLoginRequest) (*daemonv1beta1.BeginLoginResponse, error) {
	d.calls = append(d.calls, "begin")
	d.deadline, _ = ctx.Deadline()
	return &daemonv1beta1.BeginLoginResponse{Attempt: "a"}, d.begin
}

func (d *loginDesk) FinishLogin(context.Context, *daemonv1beta1.FinishLoginRequest) (*daemonv1beta1.FinishLoginResponse, error) {
	d.calls = append(d.calls, "finish")
	return &daemonv1beta1.FinishLoginResponse{Link: &daemonv1beta1.CloudLink{State: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN}}, d.finish
}

func (d *loginDesk) CancelLogin(context.Context, *daemonv1beta1.CancelLoginRequest) (*daemonv1beta1.CancelLoginResponse, error) {
	d.calls = append(d.calls, "cancel")
	return &daemonv1beta1.CancelLoginResponse{}, nil
}

func (d *loginDesk) WhoAmI(context.Context, *daemonv1beta1.WhoAmIRequest) (*daemonv1beta1.WhoAmIResponse, error) {
	d.calls = append(d.calls, "whoami")
	return nil, cmp.Or(d.asked, error(errNoDaemon))
}

func (d *loginDesk) Logout(context.Context, *daemonv1beta1.LogoutRequest) (*daemonv1beta1.LogoutResponse, error) {
	d.calls = append(d.calls, "logout")
	return nil, cmp.Or(d.asked, error(errNoDaemon))
}

func (d *loginDesk) run(ctx context.Context, args ...string) (int, string) {
	c := cloudLinkCLI{
		hello: func(ctx context.Context) error {
			d.calls = append(d.calls, "hello")
			if _, bounded := ctx.Deadline(); !bounded {
				return errors.New("the question has no limit")
			}
			return d.hello
		},
		ensure: func(ctx context.Context, _ io.Writer) error {
			d.calls = append(d.calls, "ensure")
			if _, bounded := ctx.Deadline(); bounded {
				return errors.New("the start has the limit of something else")
			}
			if d.during != nil {
				d.during(ctx)
			}
			return errors.Join(d.ensure, ctx.Err())
		},
		dial:   func() (daemonv1beta1.CloudLinkService, func(), error) { return d, func() {}, nil },
		browse: func(string) {},
	}
	var out, errs bytes.Buffer
	code := c.run(ctx, args[0], args[1:], &out, &errs)
	return code, out.String() + errs.String()
}

// inUsualFolder leaves out the folders that the caller's environment names, because the advice
// about the daemon depends on them.
func inUsualFolder(t *testing.T) {
	t.Helper()
	for _, name := range []string{"HERDSMAN_STATE_DIR", "HERDSMAN_PRIVATE_HOME"} {
		t.Setenv(name, "") // It puts the value back after the test.
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
}

// The daemon is started when, and only when, none is there, and the sign-in then goes on once.
func TestCloudLoginStartsTheDaemonOnlyWhenNoneIsThere(t *testing.T) {
	inUsualFolder(t)
	lost := fmt.Errorf("reading the answer: %w", io.ErrUnexpectedEOF)
	older := rpc.Errorf(rpc.Unimplemented, "no such procedure: x")
	login := []string{"login", "--url", "https://cloud.example.com"}
	for name, k := range map[string]struct {
		desk  loginDesk
		args  []string
		calls string
		code  int
		says  string
	}{
		"a daemon that runs":          {loginDesk{}, login, "hello begin finish", 0, "Signed in"},
		"no daemon":                   {loginDesk{hello: errNoDaemon}, login, "hello ensure begin finish", 0, "Signed in"},
		"a start that fails":          {loginDesk{hello: errNoDaemon, ensure: errors.New("manager refused")}, login, "hello ensure", 1, "manager refused"},
		"another error of the socket": {loginDesk{hello: os.ErrPermission}, login, "hello", 1, "permission denied"},
		"no answer in time":           {loginDesk{hello: context.DeadlineExceeded}, login, "hello", 1, "took too long"},
		"a daemon without a hello":    {loginDesk{hello: older}, login, "hello", 1, " daemon status"},
		"a daemon without a sign-in":  {loginDesk{begin: older}, login, "hello begin", 1, " daemon status"},
		"gone before the sign-in":     {loginDesk{hello: errNoDaemon, begin: errNoDaemon}, login, "hello ensure begin", 1, "not running"},
		"gone during the sign-in":     {loginDesk{hello: errNoDaemon, finish: errNoDaemon}, login, "hello ensure begin finish cancel", 1, "not running"},
		"lost during the sign-in":     {loginDesk{finish: lost}, login, "hello begin finish cancel", 1, "unexpected EOF"},
		"a wrong address":             {loginDesk{hello: errNoDaemon}, []string{"login", "--url", "http://cloud.example.com"}, "", 1, "the address of a Cloud is https://host"},
		"a missing client file":       {loginDesk{hello: errNoDaemon}, append(slices.Clone(login), "--client-file", "/srv/none.json"), "", 1, "none.json"},
		"bad usage":                   {loginDesk{hello: errNoDaemon}, []string{"login"}, "", 2, "--help"},
		"whoami":                      {loginDesk{hello: errNoDaemon}, []string{"whoami"}, "whoami", 1, "not running"},
		"logout":                      {loginDesk{hello: errNoDaemon}, []string{"logout"}, "logout", 1, "not running"},
		"whoami, an older daemon":     {loginDesk{asked: older}, []string{"whoami"}, "whoami", 1, " daemon status"},
		"logout, an older daemon":     {loginDesk{asked: older}, []string{"logout"}, "logout", 1, " daemon status"},
		"whoami, another refusal":     {loginDesk{asked: rpc.Errorf(rpc.FailedPrecondition, "this daemon only reads")}, []string{"whoami"}, "whoami", 1, "herdsman cloud whoami: this daemon only reads\n"},
		"an empty client file":        {loginDesk{}, append(slices.Clone(login), "--client-file", ""), "", 2, "--client-file needs a path"},
		"an empty client file, =":     {loginDesk{}, append(slices.Clone(login), "--client-file="), "", 2, "--client-file needs a path"},
		"an emptied client file":      {loginDesk{}, append(slices.Clone(login), "--client-file", "/srv/none.json", "--client-file="), "", 2, "--client-file needs a path"},
	} {
		t.Run(name, func(t *testing.T) {
			d := k.desk
			code, said := d.run(t.Context(), k.args...)
			if got := strings.Join(d.calls, " "); got != k.calls || code != k.code || !strings.Contains(said, k.says) {
				t.Errorf("%q ended with %d:\n%s", got, code, said)
			}
			if strings.Contains(said, "no such procedure") {
				t.Errorf("it shows the call:\n%s", said)
			}
		})
	}
}

// The folder and the service file decide what starts a daemon that is not running. Only whoever
// wants to sign in is sent to the sign-in, which starts the daemon of the usual folder alone.
func TestTheCloudCommandsSayHowToGetADaemon(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	usual := filepath.Join(os.Getenv("HOME"), ".herdsman-private")
	inUsualFolder(t)
	herdsman := daemonAdvice().Program()
	const service, self = "To install and start it: ", "To start it there: "
	login := func(program string) string {
		return ". If you want to sign in: " + program + " cloud login --url <url>, which starts it, or installs it first\n"
	}
	const none = "none" // The variable is not there, which is not the same as empty.
	after := func(folder string) string {
		return ". If you want to sign in, do that first, and then: " + folder + " " + herdsman + " cloud login --url <url>\n"
	}
	for name, k := range map[string]struct{ state, private, folder, says, whoami string }{
		"the usual folder":          {none, none, usual, service + herdsman + " daemon --private-home " + usual + " install", login(herdsman)},
		"the usual folder, by name": {none, usual, usual, service + herdsman + " daemon --private-home " + usual + " install", login("HERDSMAN_PRIVATE_HOME=" + usual + " " + herdsman)},
		"an empty private home":     {none, "", usual, service + herdsman + " daemon --private-home " + usual + " install", login("HERDSMAN_PRIVATE_HOME=" + usual + " " + herdsman)},
		"an empty state folder": {"", none, usual, service + "HERDSMAN_STATE_DIR= " + herdsman + " daemon --private-home " + usual + " install",
			login("HERDSMAN_STATE_DIR= HERDSMAN_PRIVATE_HOME=" + usual + " " + herdsman)},
		"another private home": {none, "/srv/private", "/srv/private", self + herdsman + " daemon --private-home /srv/private run", after("HERDSMAN_PRIVATE_HOME=/srv/private")},
		"a folder of its own":  {"/srv/state", none, "/srv/state", self + "HERDSMAN_STATE_DIR=/srv/state " + herdsman + " daemon run", after("HERDSMAN_STATE_DIR=/srv/state")},
		"both are named":       {"/srv/state", usual, "/srv/state", self + "HERDSMAN_STATE_DIR=/srv/state " + herdsman + " daemon run", after("HERDSMAN_STATE_DIR=/srv/state")},
	} {
		inUsualFolder(t)
		for name, value := range map[string]string{"HERDSMAN_STATE_DIR": k.state, "HERDSMAN_PRIVATE_HOME": k.private} {
			if value != none {
				t.Setenv(name, value)
			}
		}
		socket := filepath.Join(k.folder, "run", "daemon.sock")
		for verb, end := range map[string]string{"whoami": k.whoami, "logout": "\n"} {
			_, said := (&loginDesk{asked: &rpc.NotRunningError{Socket: socket, Err: os.ErrNotExist}}).run(t.Context(), verb)
			if !strings.Contains(said, "the daemon is not running (socket "+socket+"). ") || !strings.HasSuffix(said, k.says+end) || strings.Contains(said, "daemon start") {
				t.Errorf("%s, %s:\n%s", name, verb, said)
			}
		}
	}
}

// herdsman message tells an empty variable from none, too.
func TestAMessageCommandNamesTheFolder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	inUsualFolder(t)
	t.Setenv("HERDR_PANE_ID", "p2")
	for _, named := range []bool{false, true} {
		if named {
			t.Setenv("HERDSMAN_STATE_DIR", "")
		}
		var out, errs bytes.Buffer
		if code := runMessage([]string{"--route", "r", "enroll", "me", "orchestrator"}, nil, &out, &errs); code != 75 || strings.Contains(errs.String(), ": HERDSMAN_STATE_DIR= ") != named {
			t.Errorf("exit %d, %v: %s", code, named, errs.String())
		}
	}
}

// What a daemon does not do is no proof of its age. A bare 404 names no reason at all.
func TestTheHintAboutAnOlderDaemonIsNoVerdict(t *testing.T) {
	const may = "the daemon does not support this request. It may be older than this command."
	bare := rpc.ParseError(http.StatusNotFound, []byte("404 page not found"))
	if !bare.Guessed() {
		t.Fatal("the 404 names its reason")
	}
	for name, err := range map[string]error{"a missing procedure": rpc.Errorf(rpc.Unimplemented, "no such procedure: x"), "a bare 404": bare} {
		for _, state := range []string{"", "/srv/state"} {
			t.Setenv("HERDSMAN_STATE_DIR", state)
			said := hintOlderDaemon(err).Error()
			if !strings.HasPrefix(said, may) || !strings.HasSuffix(said, " status") || strings.Contains(said, "restart") || strings.Contains(said, "install") {
				t.Errorf("%s in %q: %s", name, state, said)
			}
		}
	}
	other := rpc.ParseError(http.StatusBadGateway, nil)
	if got := hintOlderDaemon(other); got != error(other) {
		t.Errorf("another failure became %v", got)
	}
}

// The time that a start takes is not taken from the person at Google.
func TestCloudLoginGivesThePersonAllTheTime(t *testing.T) {
	var ready time.Time
	d := loginDesk{hello: errNoDaemon, during: func(context.Context) {
		time.Sleep(50 * time.Millisecond)
		ready = time.Now()
	}}
	if code, said := d.run(t.Context(), "login", "--url", "https://cloud.example.com"); code != 0 {
		t.Fatal(said)
	}
	if d.deadline.Before(ready.Add(cloudLoginLimit)) {
		t.Errorf("%s are left", d.deadline.Sub(ready))
	}
}

func TestCloudLoginIsStoppedWhileTheDaemonStarts(t *testing.T) {
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	d := loginDesk{hello: errNoDaemon, during: func(ctx context.Context) {
		stop()
		<-ctx.Done()
	}}
	code, said := d.run(ctx, "login", "--url", "https://cloud.example.com")
	if want := cloudLinkBeta + "herdsman cloud login: it was stopped\n"; code != 1 || said != want || slices.Contains(d.calls, "begin") {
		t.Errorf("%d %q after %q", code, said, d.calls)
	}
}

// A test that forgets the fake service manager fails.
func TestNoTestReachesTheServiceManager(t *testing.T) {
	for _, name := range []string{"launchctl", "systemctl"} {
		if !slices.Contains(agenttest.Programs, name) {
			t.Errorf("a test can run %s", name)
		}
	}
	if err := ensureDaemon(t.Context(), io.Discard); err == nil || err.Error() != "no daemon in a test" {
		t.Errorf("a test can start the daemon of this account: %v", err)
	}
}

// Both fakes start the program of the service file, as the real managers do, and note what
// they are told. The daemon's pid is that of the shell that becomes it.
const (
	fakeLaunchctl = `#!/bin/sh
cd "${0%/*}" || exit 1
echo "$*" >> calls
case "$1" in
print) [ -f pid ] || { echo 'Could not find service' >&2; exit 113; }; echo "	pid = $(/bin/cat pid)" ;;
bootstrap)
	program=$(/usr/bin/sed -n '/<array>/{n;s/.*<string>\(.*\)<\/string>.*/\1/p;}' "$3")
	home=$(/usr/bin/sed -n '/--private-home/{n;s/.*<string>\(.*\)<\/string>.*/\1/p;}' "$3")
	/bin/sh -c 'echo $$ > pid; exec "$0" daemon run --private-home "$1"' "$program" "$home" > log 2>&1 < /dev/null & ;;
esac
`
	fakeSystemctl = `#!/bin/sh
cd "${0%/*}" || exit 1
echo "$*" >> calls
unit="$HOME/.config/systemd/user/herdsman-daemon.service"
case "$*" in
*LoadState*) if [ -f "$unit" ]; then echo LoadState=loaded; echo "FragmentPath=$unit"; else echo LoadState=not-found; echo FragmentPath=; fi; echo DropInPaths=; echo NeedDaemonReload=no ;;
*ActiveState*) if [ -f pid ]; then echo ActiveState=active; echo "MainPID=$(/bin/cat pid)"; else echo ActiveState=inactive; echo MainPID=0; fi ;;
*"enable --now"*)
	line=$(/usr/bin/sed -n 's/^ExecStart=//p' "$unit")
	eval "set -- $line"
	/bin/sh -c 'echo $$ > pid; exec "$@"' sh "$@" > log 2>&1 < /dev/null & ;;
esac
`
)

// The program itself, with a home and service managers of the test: the first sign-in
// installs and starts the daemon, and the next one finds it. The Cloud is one that the daemon
// refuses, so that nobody is sent to Google and the keychain is not asked.
func TestTheProgramInstallsTheDaemonForACloudLogin(t *testing.T) {
	u := newUpgradeCase(t)
	for name, script := range map[string]string{"launchctl": fakeLaunchctl, "systemctl": fakeSystemctl} {
		if err := os.WriteFile(filepath.Join(filepath.Dir(filepath.Dir(u.link)), "managers", name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	var asked atomic.Int32
	cloud := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no Cloud", http.StatusNotFound)
	}))
	defer cloud.Close()
	u.env = slices.DeleteFunc(u.env, func(v string) bool { return strings.HasPrefix(v, "HERDSMAN_PRIVATE_HOME=") })
	u.env = append(u.env, testOwnDaemon+"=1")
	login := func(env ...string) string {
		t.Helper()
		cmd := &exec.Cmd{Path: u.link, Args: []string{"herdsman", "cloud", "login", "--url", cloud.URL},
			Env: append(append([]string{"HERDSMAN_TEST_VERSION=1.0.0"}, u.env...), env...), Dir: u.home}
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Errorf("it signed in:\n%s", out)
		}
		return string(out)
	}
	unit := filepath.Join(u.home, ".config", "systemd", "user", "herdsman-daemon.service")
	if runtime.GOOS == "darwin" {
		unit = filepath.Join(u.home, "Library", "LaunchAgents", "ai.herdsman.daemon.plist")
	}

	if out := login("HERDSMAN_PRIVATE_HOME=" + filepath.Join(u.home, "other")); !strings.Contains(out, "herdsman daemon --private-home "+filepath.Join(u.home, "other")+" run") {
		t.Errorf("a folder of one's own:\n%s", out)
	}
	if _, err := os.Lstat(unit); err == nil || u.pid() != 0 || asked.Load() != 0 {
		t.Fatalf("something was installed, or pid %d runs, or the Cloud was asked %d times", u.pid(), asked.Load())
	}

	out := login()
	if !strings.Contains(out, "it is being installed as your service") || !strings.Contains(out, "herdsman daemon uninstall") {
		t.Errorf("the first sign-in says:\n%s", out)
	}
	text, err := os.ReadFile(unit)
	if err != nil || !strings.Contains(string(text), u.link) || !strings.Contains(string(text), filepath.Join(u.home, ".herdsman-private")) {
		t.Fatalf("%v:\n%s", err, text)
	}
	pid := u.pid()
	if pid <= 1 || asked.Load() == 0 {
		t.Fatalf("pid %d, and the Cloud was asked %d times:\n%s", pid, asked.Load(), out)
	}
	// An older program tells people to install the version that the database names.
	account, err := store.Open(filepath.Join(u.home, ".herdsman-private", "daemon", "account.db"), store.Reader, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	defer account.Close()
	var by string
	if err := account.Query("SELECT v FROM meta WHERE k = 'created_by'", nil, func(r store.Row) error { by = r.Text(0); return nil }); err != nil || by != "1.0.0" {
		t.Errorf("the database is of herdsman %q, %v", by, err)
	}
	if out := login(); strings.Contains(out, "service") || u.pid() != pid {
		t.Errorf("the second sign-in, with pid %d after %d, says:\n%s", u.pid(), pid, out)
	}
}

// The texts of the other cloud commands name the sign-in for the folder that they asked. A copy in
// a shell without the variable must not install the service of the usual folder.
func TestTheOtherCloudTextsNameTheFolderOfTheSignIn(t *testing.T) {
	const address = "https://[::1]:8443"
	texts := func() map[string]string {
		var none, ended, unfinished bytes.Buffer
		showCloudLink(&daemonv1beta1.CloudLink{State: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_OUT, Address: address, Unconfirmed: "x"}, &unfinished)
		showCloudLink(&daemonv1beta1.CloudLink{State: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_OUT}, &none)
		showCloudLink(&daemonv1beta1.CloudLink{State: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_ENDED, Address: address}, &ended)
		return map[string]string{signInFirst(): " with: @login --url <url>", strings.TrimSpace(none.String()): " with: @login --url <url>", strings.TrimSpace(ended.String()): " with: @login --url '" + address + "'",
			strings.TrimSpace(unfinished.String()): " again: @logout"}
	}
	for name, before := range map[string]string{"": "", "HERDSMAN_STATE_DIR": "HERDSMAN_STATE_DIR='/srv/a folder' ", "HERDSMAN_PRIVATE_HOME": "HERDSMAN_PRIVATE_HOME='/srv/a folder' "} {
		inUsualFolder(t)
		if name != "" {
			t.Setenv(name, "/srv/a folder")
		}
		for text, end := range texts() {
			if want := strings.Replace(end, "@", before+daemonAdvice().Program()+" cloud ", 1); !strings.HasSuffix(text, want) {
				t.Errorf("%s: %q does not end with %q", name, text, want)
			}
		}
	}
}
