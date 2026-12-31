package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// The moments of a start at which a person or a limit can end it.
const (
	beforeTheFile  = "before the file"
	beforeTheStart = "before the start"
	afterTheStart  = "after the start"
)

// endedLogin is herdsman cloud login with the real start of the daemon, on a computer of the
// test: a home of its own, and a service manager that notes its orders and starts nothing.
type endedLogin struct {
	t      *testing.T
	goos   string
	at     string // the moment at which end runs
	end    func()
	orders []string
	s      *daemon.Supervisor
}

func newEndedLogin(t *testing.T, goos, at string) *endedLogin {
	t.Helper()
	home, err := os.MkdirTemp("", "he") // A socket's path has to be short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("PATH", home) // No herdsman is there, so the advice has the path of this one.
	l := &endedLogin{t: t, goos: goos, at: at}
	l.s = &daemon.Supervisor{Home: home, PrivateHome: filepath.Join(home, ".herdsman-private"), Binary: "/usr/local/bin/herdsman",
		Version: "1.0.0", GOOS: goos, Run: l.order, Query: l.query, Sleep: func(time.Duration) { l.reached(afterTheStart) }}
	return l
}

func (l *endedLogin) reached(moment string) {
	if moment == l.at {
		l.end()
	}
}

func (l *endedLogin) order(_ string, args ...string) error {
	if slices.Contains(args, "daemon-reload") {
		l.reached(beforeTheStart)
		return nil
	}
	l.orders = append(l.orders, strings.Join(args, " "))
	return nil
}

func (l *endedLogin) query(_ string, args ...string) (string, error) {
	switch {
	case l.goos == "darwin":
		if l.s.Installed() {
			l.reached(beforeTheStart)
		}
		return "", errors.New("Could not find service")
	case !slices.Contains(args, "LoadState"):
		return "ActiveState=inactive\nMainPID=0\n", nil
	case l.s.Installed():
		return "LoadState=loaded\nFragmentPath=" + l.s.UnitPath() + "\nDropInPaths=\nNeedDaemonReload=no\n", nil
	}
	return "LoadState=not-found\nFragmentPath=\nDropInPaths=\nNeedDaemonReload=no\n", nil
}

// Write lets the end come while the person is told.
func (l *endedLogin) Write(p []byte) (int, error) {
	if bytes.Contains(p, []byte("it is being installed")) {
		l.reached(beforeTheFile)
	}
	return len(p), nil
}

// run ends when the context of the login has err.
func (l *endedLogin) run(err error) (int, string) {
	ctx, end := context.WithCancel(l.t.Context())
	defer end()
	if errors.Is(err, context.DeadlineExceeded) {
		ctx = &expiring{Context: ctx}
	}
	var out, errs bytes.Buffer
	c := cloudLinkCLI{
		hello: func(context.Context) error { return errNoDaemon },
		ensure: func(ctx context.Context, stderr io.Writer) error {
			l.end = func() {
				end()
				<-ctx.Done() // A context hears of the end of another one a moment later.
			}
			env := &daemon.AdminEnv{Getenv: func(string) string { return "" }, Stdout: &out, Stderr: io.MultiWriter(stderr, l), Version: "1.0.0", Supervisor: l.s}
			return env.EnsureRunning(ctx)
		},
		dial: func() (daemonv1beta1.CloudLinkService, func(), error) {
			l.t.Error("it went on to the sign-in")
			return nil, nil, errNoDaemon
		},
	}
	code := c.run(ctx, "login", []string{"--url", "https://cloud.example.com"}, &out, &errs)
	return code, out.String() + errs.String()
}

// expiring is a context whose end is that of its time.
type expiring struct{ context.Context }

// Value hides the context inside, whose end the contexts that are made from this one would take.
func (c *expiring) Value(any) any { return nil }

func (c *expiring) Err() error {
	if c.Context.Err() != nil {
		return context.DeadlineExceeded
	}
	return nil
}

// A sign-in that ends while the daemon is installed says, once and before its error, what it
// has done by then: whether a person or a limit ends it, and at whatever moment.
func TestAnEndedCloudLoginSaysWhatItDid(t *testing.T) {
	const announced = "herdsman: the daemon was not installed, so it is being installed as your service and started. It goes on with recorded work, and starts at each login from now on\n" +
		"herdsman: if this command installs it, undo that with: /usr/local/bin/herdsman daemon uninstall\n"
	ends := map[string]struct {
		err  error
		says string
	}{
		"cancelled":   {context.Canceled, "it was stopped"},
		"out of time": {context.DeadlineExceeded, "it took too long, so it was stopped"},
	}
	moments := map[string]struct {
		made   bool
		orders map[string]int
		says   string
	}{
		beforeTheFile:  {false, nil, "this command installed and started nothing"},
		beforeTheStart: {true, nil, "this command made the service file FILE, which stays. It did not enable or start the service"},
		afterTheStart:  {true, map[string]int{"darwin": 2, "linux": 1}, "this command made the service file FILE, which stays. The service manager accepted this command's request to enable and start the service"},
	}
	for _, goos := range []string{"darwin", "linux"} {
		for how, end := range ends {
			for at, moment := range moments {
				t.Run(goos+", "+how+" "+at, func(t *testing.T) {
					l := newEndedLogin(t, goos, at)
					code, said := l.run(end.err)
					want := cloudLinkBeta + announced + "herdsman: " + strings.ReplaceAll(moment.says, "FILE", l.s.UnitPath()) + "\nherdsman cloud login: " + end.says + "\n"
					if code != 1 || said != want {
						t.Errorf("it ended with %d and says\n%swant\n%s", code, said, want)
					}
					if len(l.orders) != moment.orders[goos] || l.s.Installed() != moment.made {
						t.Errorf("installed %v, and the service manager got %q", l.s.Installed(), l.orders)
					}
					if left, _ := filepath.Glob(filepath.Join(filepath.Dir(l.s.UnitPath()), ".daemon.*")); len(left) != 0 {
						t.Errorf("%v stays", left)
					}
				})
			}
		}
	}
}
