package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloudlink/cloudlinktest"
	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// noApp stands for the herdr app, which these tests never run.
type noApp struct{}

func (noApp) Run(context.Context, herdrapp.Invocation) (herdrapp.Output, error) {
	return herdrapp.Output{Exit: 1}, errors.New("the herdr app is not run in these tests")
}

// typist is a terminal at which somebody types.
type typist struct {
	io.Reader
	shown *bytes.Buffer
}

func (t typist) Write(p []byte) (int, error) { return t.shown.Write(p) }
func (typist) Close() error                  { return nil }

// cloudDesk runs the commands against a daemon in a folder of the test, a provider and a
// Cloud that listen on this machine, and a keychain in memory.
type cloudDesk struct {
	t        *testing.T
	google   *oidctest.Provider
	cloud    *cloudlinktest.Cloud
	keychain *oidctest.Keychain
	socket   string
	answer   string // what the person types, or "" when there is no terminal
	secret   string
	asked    bytes.Buffer
}

func newCloudDesk(t *testing.T) *cloudDesk {
	t.Helper()
	base, err := os.MkdirTemp("", "hl") // A socket's path has to be short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home, private := filepath.Join(base, "h"), filepath.Join(base, "p")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	k := &cloudDesk{t: t, keychain: &oidctest.Keychain{}, google: oidctest.Start(t, "ann@example.org", time.Now), socket: daemon.SocketPath(private)}
	k.cloud = &cloudlinktest.Cloud{Now: time.Now, SignInSettings: cloudlinktest.SignInSettings{Issuer: k.google.URL, ClientID: "herdsman", Domain: "example.org"}}
	server := httptest.NewServer(k.cloud)
	t.Cleanup(server.Close)
	k.cloud.Address = server.URL
	d := daemon.New(daemon.Config{Home: home, PrivateHome: private, Version: daemonVersion(), Secrets: k.keychain, CloudIssuer: k.google.URL,
		HerdrSocket: filepath.Join(base, "no-herdr.sock"), Procs: func() ([]daemon.Proc, error) { return nil, nil },
		Core: daemon.CoreConfig{Socket: filepath.Join(base, "no-core.sock"), App: noApp{}, AppHome: filepath.Join(base, "app"),
			Environ: []string{"PATH=/usr/bin:/bin", "HOME=" + home}, NoReconcile: true}})
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	return k
}

func (k *cloudDesk) run(args ...string) (code int, stdout, stderr string) {
	k.t.Helper()
	var out, errs bytes.Buffer
	c := cloudLinkCLI{
		dial: func() (daemonv1beta1.CloudLinkService, func(), error) {
			return client.DialCloudLink(client.Options{Socket: k.socket})
		},
		tty: func() (io.ReadWriteCloser, error) {
			if k.answer == "" {
				return nil, errors.New("no terminal")
			}
			return typist{strings.NewReader(k.answer + "\n"), &k.asked}, nil
		},
		browse: func(address string) {
			if err := k.google.Agree(address); err != nil {
				k.t.Error(err)
			}
		},
		secret: func(context.Context) (string, error) { return k.secret, nil },
	}
	code = c.run(k.t.Context(), args[0], args[1:], &out, &errs)
	for _, secret := range append(k.cloud.Secrets(), "refresh-1", "PLANTED") {
		if strings.Contains(out.String()+errs.String()+k.asked.String(), secret) {
			k.t.Errorf("%q shows %s", args, secret)
		}
	}
	if code != 2 && !strings.HasPrefix(errs.String(), cloudLinkBeta) {
		k.t.Errorf("%q does not say that it is a beta: %s", args, errs.String())
	}
	return code, out.String(), strings.TrimPrefix(errs.String(), cloudLinkBeta)
}

// want runs a command and looks for texts in both of its outputs.
func (k *cloudDesk) want(code int, texts []string, args ...string) string {
	k.t.Helper()
	got, out, errs := k.run(args...)
	for _, text := range texts {
		if !strings.Contains(out+errs, text) {
			k.t.Errorf("%q lacks %q:\n%s%s", args, text, out, errs)
		}
	}
	if got != code {
		k.t.Errorf("%q ended with %d, want %d:\n%s%s", args, got, code, out, errs)
	}
	return out
}

func TestCloudLoginWhoamiLogout(t *testing.T) {
	k := newCloudDesk(t)
	at := k.cloud.Address
	k.want(1, []string{"Nobody is signed in to a Cloud."}, "whoami")
	k.want(0, []string{"Nobody was signed in to a Cloud."}, "logout")
	k.google.Demand("PLANTED")
	k.secret = "PLANTED"
	k.want(0, []string{"Signed in to " + at + " as ann@example.org until "}, "login", "--address", at)
	k.want(0, []string{"Signed in to " + at + " as ann@example.org until "}, "whoami")

	k.google.Be("bob@example.org", "example.org")
	k.want(1, []string{"ann@example.org is signed in on this computer", "no terminal", "herdsman cloud logout"}, "login", "--address", at)
	k.answer = "n"
	k.want(1, []string{"nothing has changed: ann@example.org is still signed in"}, "login", "--address", at)
	k.want(0, []string{"ann@example.org"}, "whoami")
	k.answer = "y"
	k.asked.Reset()
	k.want(0, []string{"as bob@example.org"}, "login", "--address", at)
	if text := k.asked.String(); !strings.Contains(text, "ann@example.org is signed in") {
		t.Errorf("asked %q", text)
	}

	var got map[string]string
	if err := json.Unmarshal([]byte(k.want(0, nil, "whoami", "--json")), &got); err != nil {
		t.Fatal(err)
	}
	ends, err := time.Parse(time.RFC3339, got["session_ends_at"])
	if left := time.Until(ends); err != nil || left < 23*time.Hour || left > 24*time.Hour || got["state"] != "signed_in" || got["email"] != "bob@example.org" || got["address"] != at || got["experimental"] == "" {
		t.Errorf("%v, %v", got, err)
	}
	k.want(0, []string{"Signed out of " + at}, "logout")
	k.want(1, []string{"Nobody is signed in to a Cloud."}, "whoami")
	if open := k.cloud.Open(); len(open) != 0 || k.keychain.Len() != 0 {
		t.Errorf("%q are signed in, and the keychain has %d items", open, k.keychain.Len())
	}
}

func TestCloudLoginTakesTheSecretFromTheClientsFile(t *testing.T) {
	k := newCloudDesk(t)
	k.google.Demand("PLANTED")
	k.secret = "wrong"
	file := filepath.Join(t.TempDir(), "client.json")
	write := func(id string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(`{"installed":{"client_id":"`+id+`","client_secret":"PLANTED"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("another")
	k.want(1, []string{"another client"}, "login", "--address", k.cloud.Address, "--client-file", file)
	write("herdsman")
	k.want(0, []string{"as ann@example.org"}, "login", "--address", k.cloud.Address, "--client-file", file)
}

func TestCloudLinkUsage(t *testing.T) {
	never := cloudLinkCLI{dial: func() (daemonv1beta1.CloudLinkService, func(), error) {
		t.Error("the daemon was asked")
		return nil, nil, errors.New("no")
	}}
	for _, args := range [][]string{
		{"login"}, {"login", "--address"}, {"login", "--address", "https://a.example", "x"}, {"login", "--token", "PLANTED"},
		{"whoami", "x"}, {"whoami", "--json=PLANTED"}, {"logout", "--address", "https://a.example"},
	} {
		var out, errs bytes.Buffer
		if code := never.run(t.Context(), args[0], args[1:], &out, &errs); code != 2 || strings.Contains(errs.String(), "PLANTED") {
			t.Errorf("%q ended with %d: %s", args, code, errs.String())
		}
	}
	// service_test.go keeps the tests away from the person's own daemon.
	for _, verb := range []string{"whoami", "logout"} {
		var out, errs bytes.Buffer
		if code := commands["cloud"].run([]string{verb}, nil, &out, &errs); code != 1 || !strings.Contains(errs.String(), "no daemon in a test") {
			t.Errorf("%s ended with %d: %s", verb, code, errs.String())
		}
	}
}

// The command for a server has verbs of its own.
func TestCloudLinkLeavesTheOtherVerbs(t *testing.T) {
	c := withCloudLink(command{name: "cloud", help: "usage: herdsman cloud serve\n", subHelp: map[string]string{"serve": "S"},
		run: func(args []string, _ io.Reader, stdout, _ io.Writer) int {
			_, _ = io.WriteString(stdout, strings.Join(args, " "))
			return 7
		}})
	var out, errs bytes.Buffer
	if code := c.run([]string{"serve", "a"}, nil, &out, &errs); code != 7 || out.String() != "serve a" {
		t.Errorf("%d, %s", code, out.String())
	}
	if !strings.HasPrefix(c.help, "usage: herdsman cloud serve\n") || !strings.Contains(c.help, "herdsman cloud login") || c.subHelp["serve"] != "S" || c.subHelp["login"] != cloudLoginHelp {
		t.Errorf("%s, %v", c.help, c.subHelp)
	}
	alone := withCloudLink(command{name: "cloud"})
	if code := alone.run([]string{"serve"}, nil, &out, &errs); code != 2 || !strings.HasPrefix(errs.String(), "usage: herdsman cloud login") {
		t.Errorf("%d, %s", code, errs.String())
	}
}

// A Cloud chooses its texts, and a terminal acts on some characters.
func TestCloudTextsAreHarmlessAtATerminal(t *testing.T) {
	const bad = "a\x1b[2J"
	var out bytes.Buffer
	showCloudLink(&daemonv1beta1.CloudLink{State: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_SIGNED_IN, Address: bad, Email: bad, Unconfirmed: bad}, &out)
	showCloudLink(&daemonv1beta1.CloudLink{State: daemonv1beta1.CloudLinkState_CLOUD_LINK_STATE_ENDED, Address: bad}, &out)
	if strings.Contains(out.String(), "\x1b") {
		t.Errorf("%q", out.String())
	}
}
