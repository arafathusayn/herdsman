package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"net/url"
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

// cloudDesk runs the commands against a daemon in a folder of the test, a provider and a
// Cloud that listen on this machine, and a keychain in memory.
type cloudDesk struct {
	t        *testing.T
	google   *oidctest.Provider
	cloud    *cloudlinktest.Cloud
	keychain *oidctest.Keychain
	socket   string
	secret   string
	server   *httptest.Server // where the Cloud listens
	log      chan string      // what the daemon says about the Cloud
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
	k := &cloudDesk{t: t, keychain: &oidctest.Keychain{}, google: oidctest.Start(t, "ann@example.org", time.Now), socket: daemon.SocketPath(private), log: make(chan string, 100)}
	k.cloud = &cloudlinktest.Cloud{Now: time.Now, SignInSettings: cloudlinktest.SignInSettings{Issuer: k.google.URL, ClientID: "herdsman", Domain: "example.org"}}
	server := httptest.NewServer(k.cloud)
	t.Cleanup(server.Close)
	k.server, k.cloud.Address = server, server.URL
	d := daemon.New(daemon.Config{Home: home, PrivateHome: private, Version: daemonVersion(), Secrets: k.keychain, CloudIssuer: k.google.URL,
		Log: func(line string) {
			if strings.Contains(line, "cloud: ") {
				k.log <- line
			}
		},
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
		hello:  func(ctx context.Context) error { return helloAt(ctx, client.Options{Socket: k.socket}) },
		ensure: func(context.Context, io.Writer) error { k.t.Error("a daemon that runs was started"); return nil },
		dial: func() (daemonv1beta1.CloudLinkService, func(), error) {
			return client.DialCloudLink(client.Options{Socket: k.socket})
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
		if strings.Contains(out.String()+errs.String(), secret) {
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
	k.want(0, []string{"Signed in to " + at + " as ann@example.org until "}, "login", "--url", at)
	k.want(0, []string{"Signed in to " + at + " as ann@example.org until "}, "whoami")

	k.google.Be("bob@example.org", "example.org")
	if out := k.want(1, []string{"somebody else is signed in", "herdsman cloud logout"}, "login", "--url", at); strings.Contains(out, "ann@") {
		t.Errorf("it says who: %s", out)
	}
	k.want(0, []string{"ann@example.org"}, "whoami")
	k.want(0, []string{"Signed out of " + at}, "logout")
	k.want(0, []string{"as bob@example.org"}, "login", "--url", at)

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
	write := func(id, secret string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(`{"installed":{"client_id":"`+id+`"`+secret+`}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("another", `,"client_secret":"PLANTED"`)
	k.want(1, []string{"another client"}, "login", "--url", k.cloud.Address, "--client-file", file)
	write("herdsman", `,"client_secret":"PLANTED"`)
	k.want(0, []string{"as ann@example.org"}, "login", "--url", k.cloud.Address, "--client-file", file)
	// A file without one is no answer, so the person is asked.
	write("herdsman", "")
	k.secret = "PLANTED"
	k.want(0, []string{"as ann@example.org"}, "login", "--url", k.cloud.Address, "--client-file", file)
	k.secret = ""
	k.want(1, []string{"demands the client's secret"}, "login", "--url", k.cloud.Address, "--client-file", file)
}

// The address is all that a person needs when the Cloud gives the client's secret. A file wins
// over it, also over a good one, and also when the file has only an id.
func TestCloudLoginNeedsOnlyTheAddress(t *testing.T) {
	k := newCloudDesk(t)
	k.google.Demand("PLANTED-good")
	file := filepath.Join(t.TempDir(), "client.json")
	login := func(what, clouds, files, typed string, code int, texts ...string) {
		t.Helper()
		k.cloud.ClientSecret, k.secret = clouds, typed
		args := []string{"login", "--url", k.cloud.Address}
		if files != "" {
			if err := os.WriteFile(file, []byte(files), 0o600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--client-file", file)
		}
		got, out, errs := k.run(args...)
		if got != code {
			t.Errorf("%s ended with %d:\n%s%s", what, got, out, errs)
		}
		for _, text := range texts {
			if !strings.Contains(out+errs, text) {
				t.Errorf("%s lacks %q:\n%s%s", what, text, out, errs)
			}
		}
		if admin := strings.Contains(errs, "admin"); admin != (what == "a wrong one of the Cloud") {
			t.Errorf("%s: it speaks of the admin: %v", what, admin)
		}
	}
	const (
		in     = "as ann@example.org until"
		good   = `{"installed":{"client_id":"herdsman","client_secret":"PLANTED-good"}}`
		bad    = `{"installed":{"client_id":"herdsman","client_secret":"PLANTED-bad"}}`
		idOnly = `{"installed":{"client_id":"herdsman"}}`
	)
	login("the address alone", "PLANTED-good", "", "PLANTED-bad", 0, in)
	login("a wrong one of the Cloud", "PLANTED-bad", "", "PLANTED-good", 1, "the Cloud's admin has to look at the client's file on the server")
	login("a good file and a wrong one of the Cloud", "PLANTED-bad", good, "PLANTED-bad", 0, in)
	login("a wrong file and a good one of the Cloud", "PLANTED-good", bad, "PLANTED-good", 1, "did not take the client or its secret")
	login("a file with an id and a good answer", "PLANTED-bad", idOnly, "PLANTED-good", 0, in)
	login("a file with an id and a wrong answer", "PLANTED-good", idOnly, "PLANTED-bad", 1, "did not take the client or its secret")
	login("a Cloud that gives none", "", "", "PLANTED-good", 0, in)
	k.want(0, []string{in}, "whoami")
}

func TestCloudLogoutWithoutTheCloud(t *testing.T) {
	k := newCloudDesk(t)
	at := k.cloud.Address
	k.want(0, nil, "login", "--url", at)
	k.cloud.Forget("SignOut")
	const later = ". If the Cloud still has that session, it ends it by itself, at the latest 24 hours after the sign-out. To try again at once, before anybody signs in again: "
	k.want(0, []string{"Signed out of " + at, "not everything is done yet, and the daemon tries again: the Cloud does not work at the moment" + later, " cloud logout\n"}, "logout")
	k.want(1, []string{"Nobody is signed in to a Cloud.", "At " + at + ": the sign-out is not finished; herdsman tries it again" + later, " cloud logout\n"}, "whoami")
	k.google.Be("bob@example.org", "example.org")
	k.want(1, []string{"a sign-out at " + at + " is not finished", "herdsman cloud logout"}, "login", "--url", at)
	// The end of a login also has the daemon try the sign-out again. It has to have given up,
	// or it can be done with it before the next command.
	select {
	case line := <-k.log:
		if !strings.Contains(line, "the Cloud does not work at the moment") {
			t.Errorf("the daemon says %q", line)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon did not try the sign-out again")
	}
	k.cloud.Forget("")
	if code, out, errs := k.run("logout"); code != 0 || out != "Signed out of "+at+".\n" || errs != "" {
		t.Errorf("a sign-out that is finished ends with %d and says:\n%s%s", code, out, errs)
	}
	if open := k.cloud.Open(); len(open) != 0 || k.keychain.Len() != 0 {
		t.Errorf("%q are signed in, and the keychain has %d items", open, k.keychain.Len())
	}
}

// The command for another try ends whoever is signed in when it runs. So nobody hears of it
// while somebody is.
func TestAnOldSignOutIsNoReasonToSignOutNow(t *testing.T) {
	k := newCloudDesk(t)
	at := k.cloud.Address
	k.want(0, nil, "login", "--url", at)
	k.cloud.Forget("SignOut")
	k.want(0, []string{" cloud logout"}, "logout")
	k.want(0, nil, "login", "--url", at)
	if code, out, errs := k.run("whoami"); code != 0 || !strings.HasPrefix(out, "Signed in to "+at) || strings.Contains(out+errs, "logout") {
		t.Errorf("whoami ends with %d and says:\n%s%s", code, out, errs)
	}
	if n := len(k.cloud.Open()); n != 2 {
		t.Errorf("the Cloud has %d sessions, want the one of before too", n)
	}
}

// keptLink is a daemon whose keychain did not take the sign-out.
type keptLink struct{ daemonv1beta1.CloudLinkService }

func (keptLink) Logout(context.Context, *daemonv1beta1.LogoutRequest) (*daemonv1beta1.LogoutResponse, error) {
	return &daemonv1beta1.LogoutResponse{Address: "https://a.example", Unfinished: "the keychain is locked", StillKept: true}, nil
}

func TestCloudLogoutWithoutTheKeychain(t *testing.T) {
	var out, errs bytes.Buffer
	c := cloudLinkCLI{dial: func() (daemonv1beta1.CloudLinkService, func(), error) { return keptLink{}, func() {}, nil }}
	code := c.run(t.Context(), "logout", nil, &out, &errs)
	if want := "it is not deleted from this computer yet; the daemon tries again: the keychain is locked. If the Cloud still has that session, "; code != 1 || !strings.Contains(errs.String(), want) || !strings.HasSuffix(errs.String(), " cloud logout\n") {
		t.Errorf("it ends with %d and says:\n%s", code, errs.String())
	}
}

func TestCloudLinkUsage(t *testing.T) {
	never := cloudLinkCLI{dial: func() (daemonv1beta1.CloudLinkService, func(), error) {
		t.Error("the daemon was asked")
		return nil, nil, errors.New("no")
	}}
	for _, args := range [][]string{
		{"login"}, {"login", "--url"}, {"login", "--url", "https://a.example", "x"}, {"login", "--token", "PLANTED"},
		{"whoami", "x"}, {"whoami", "--json=PLANTED"}, {"logout", "--url", "https://a.example"},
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

// A person reads why it did not work, and nothing about the socket to the daemon.
func TestACloudLoginThatIsRefusedSaysOnlyWhy(t *testing.T) {
	k := newCloudDesk(t)
	for _, address := range []string{"http://cloud.example.com", "not an address", k.cloud.Address + "/nothing"} {
		code, out, errs := k.run("login", "--url", address)
		if code != 1 || out != "" || !strings.HasPrefix(errs, "herdsman cloud login: ") || len(errs) < 40 {
			t.Errorf("%s: %d %q %q", address, code, out, errs)
		}
		for _, inside := range []string{"Post ", "/rpc/", "failed_precondition", "invalid_argument", "unavailable:"} {
			if strings.Contains(errs, inside) {
				t.Errorf("%s: %q is in %q", address, inside, errs)
			}
		}
	}
}

// What is known without the Cloud says so once, with the reason.
func TestCloudWhoamiSaysOnceThatTheCloudIsAway(t *testing.T) {
	k := newCloudDesk(t)
	k.want(0, nil, "login", "--url", k.cloud.Address)
	k.server.Close()
	code, out, errs := k.run("whoami")
	first, rest, _ := strings.Cut(out, "\n")
	if code != 0 || !strings.HasPrefix(first, "Signed in to "+k.cloud.Address+" as ann@example.org until ") ||
		rest != "That is what this computer knows, because there is no connection to the Cloud.\n" {
		t.Errorf("%d %q %q", code, out, errs)
	}
}

// Ctrl-C ends the call to the daemon, and the error of that call has its address.
func TestAStoppedCloudLoginSaysNoAddress(t *testing.T) {
	k := newCloudDesk(t)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	link := cloudLinkCLI{
		hello: func(ctx context.Context) error { return helloAt(ctx, client.Options{Socket: k.socket}) },
		dial: func() (daemonv1beta1.CloudLinkService, func(), error) {
			return client.DialCloudLink(client.Options{Socket: k.socket})
		},
		browse: func(string) { stop() },
	}
	var out, errs bytes.Buffer
	code := link.run(ctx, "login", []string{"--url", k.cloud.Address}, &out, &errs)
	if want := cloudLinkBeta + "herdsman cloud login: it was stopped\n"; code != 1 || errs.String() != want {
		t.Errorf("%d %q, want %q", code, errs.String(), want)
	}
	inside := &url.Error{Op: "Post", URL: "http://herdsman/rpc/x", Err: io.ErrUnexpectedEOF}
	for _, err := range []error{inside, fmt.Errorf("again: %w", inside)} {
		if got := cloudWords(err); got != "unexpected EOF" {
			t.Errorf("%v became %q", err, got)
		}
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
