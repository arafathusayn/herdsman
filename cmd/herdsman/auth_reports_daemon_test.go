package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	usagepkg "github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/sdk/client"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// reportsDesk is a real daemon in a folder of its own, with a pretended provider and a
// keychain in memory. Its reports wait and are never sent.
type reportsDesk struct {
	t        *testing.T
	google   *oidctest.Provider
	settings *configv1.UsageOrg
	db       store.Conn
	socket   string
	inWait   func() // happens while the browser is open
}

func newReportsDesk(t *testing.T) *reportsDesk {
	t.Helper()
	base, err := os.MkdirTemp("", "hr") // A socket's path has to be short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	home, private := filepath.Join(base, "h"), filepath.Join(base, "p")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	k := &reportsDesk{t: t, google: oidctest.Start(t, "ada@example.org", time.Now), socket: daemon.SocketPath(private)}
	id := "herdsman"
	k.settings = &configv1.UsageOrg{Endpoints: []string{"https://a.example", "https://b.example"}, Services: []string{"claude"},
		Issuer: &k.google.URL, ClientId: &id, RequiredClaims: map[string]string{"hd": "example.org"}}
	_, text, err := net.SplitHostPort(freePort(t))
	if err != nil {
		t.Fatal(err)
	}
	number, err := strconv.Atoi(text)
	if err != nil {
		t.Fatal(err)
	}
	enabled, port := true, int32(number)
	d := daemon.New(daemon.Config{Home: home, PrivateHome: private, Version: daemonVersion(), Secrets: &oidctest.Keychain{}, HoldUsage: true,
		Usage: func() (*configv1.Usage, error) {
			return &configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Orgs: map[string]*configv1.UsageOrg{"acme": k.settings}}, nil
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
	if k.db, err = store.Open(filepath.Join(private, "daemon", "account.db"), store.Writer, store.KindAccount); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k.db.Close() })
	return k
}

// login runs herdsman auth login, with a browser whose person agrees.
func (k *reportsDesk) login() string {
	k.t.Helper()
	var out, errs bytes.Buffer
	a := authCLI{
		dial: func() (daemonv1.AuthService, func(), error) {
			sdk, err := client.Dial(client.Options{Socket: k.socket})
			if err != nil {
				return nil, nil, err
			}
			return sdk.Auth, sdk.Close, nil
		},
		tty: func() (io.ReadWriteCloser, error) { return nil, os.ErrNotExist },
		browse: func(address string) {
			if k.inWait != nil {
				k.inWait()
			}
			if err := k.google.Agree(address); err != nil {
				k.t.Error(err)
			}
		},
	}
	if code := a.run(k.t.Context(), []string{"login"}, &out, &errs); code != 0 || errs.Len() > 0 {
		k.t.Fatalf("%d\n%s%s", code, out.String(), errs.String())
	}
	k.t.Logf("herdsman auth login\n%s", out.String())
	return out.String()
}

func (k *reportsDesk) status() string {
	k.t.Helper()
	sdk, err := client.Dial(client.Options{Socket: k.socket})
	if err != nil {
		k.t.Fatal(err)
	}
	defer sdk.Close()
	got, err := sdk.Usage.Status(k.t.Context(), &daemonv1.UsageServiceStatusRequest{})
	if err != nil {
		k.t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := showUsageStatus(got, false, &out); err != nil {
		k.t.Fatal(err)
	}
	k.t.Logf("herdsman usage status\n%s", out.String())
	return out.String()
}

// work says yes to reports about the own account, and queues one of them and one other for
// each address.
func (k *reportsDesk) work() {
	k.t.Helper()
	box := outbox.New(k.db, "acme")
	_, signIn, err := box.Consents()
	if err != nil {
		k.t.Fatal(err)
	}
	if err := box.Agree("claude", k.settings.GetEndpoints(), usagepkg.Revision(signIn, k.settings.GetEndpoints())); err != nil {
		k.t.Fatal(err)
	}
	if err := box.Deliver(usagepkg.Rules{Endpoints: k.settings.GetEndpoints()}, "claude", func(usagepkg.Person, string) []usagepkg.Event {
		return []usagepkg.Event{{ID: "own-" + signIn, Name: usagepkg.EventTokens, Service: "claude", Personal: true, Time: time.Now()}, {ID: "day-" + signIn, Name: usagepkg.EventActive, Time: time.Now()}}
	}); err != nil {
		k.t.Fatal(err)
	}
}

// The command, the socket and the daemon together, as a person reads it: a first sign-in, one
// more, one after the sign-in has ended, and somebody else.
func TestSignInsAndTheirReportsWithTheRealDaemon(t *testing.T) {
	k := newReportsDesk(t)
	want := func(what, got string, parts ...string) {
		t.Helper()
		for _, part := range parts {
			if !strings.Contains(got, part) {
				t.Errorf("%s: no %q in\n%s", what, part, got)
			}
		}
	}
	if out := k.login(); strings.Contains(out, "delete") || !strings.Contains(out, "Signed in as ada@example.org.") {
		t.Errorf("a first sign-in:\n%s", out)
	}
	k.work()
	want("the same person", k.login(), "for acme", "(2 now)", "(4 now)", "deleted 2 reports that waited: 2 about a personal account and 0 others", "herdsman usage personal on <service> --org acme")
	if out := k.status(); strings.Contains(out, "deletes") {
		t.Errorf("a sign-in that is good:\n%s", out)
	}
	k.work()
	if err := store.EndUsage(k.db, "acme"); err != nil {
		t.Fatal(err)
	}
	want("an ended sign-in", k.status(), "Mind that a new sign-in deletes the 2 reports about your own account that wait at all addresses. Sign in again with: herdsman auth login --org acme")
	k.google.Be("bob@example.org", "example.org")
	// The two days of before the second sign-in wait too.
	want("somebody else", k.login(), "(2 now)", "(6 now)", "Signed in as bob@example.org.", "deleted 6 reports that waited: 2 about a personal account and 4 others")
	want("afterwards", k.status(), "Signed in as bob@example.org.", "https://a.example: no report was taken since the daemon started or you signed in; 0 waiting")
}

// Nothing waits and nobody said yes when the sign-in begins. A session of the person of before
// still reports its day while the browser is open, and it goes when somebody else signs in.
func TestAReportOfTheLastMomentWasAnnounced(t *testing.T) {
	k := newReportsDesk(t)
	k.login()
	k.google.Be("bob@example.org", "example.org")
	k.inWait = func() {
		if err := outbox.New(k.db, "acme").Deliver(usagepkg.Rules{Endpoints: k.settings.GetEndpoints()}, "claude", func(usagepkg.Person, string) []usagepkg.Event {
			return []usagepkg.Event{{ID: "day", Name: usagepkg.EventActive, Time: time.Now()}}
		}); err != nil {
			t.Error(err)
		}
	}
	before, after, found := strings.Cut(k.login(), "Sign in in your browser")
	if !found || !strings.Contains(before, "If somebody else was signed in for acme before, every report that still waits when this sign-in is complete is deleted.") {
		t.Errorf("before the address: %q", before)
	}
	if !strings.Contains(after, "Signed in as bob@example.org.\nThis sign-in deleted 2 reports that waited: 0 about a personal account and 2 others.\n") {
		t.Errorf("afterwards: %q", after)
	}
}
