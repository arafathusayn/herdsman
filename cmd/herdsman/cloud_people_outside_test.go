package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/identity/oidctest"
	"github.com/arafathusayn/herdsman/sdk/client"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	daemonv1beta1 "github.com/arafathusayn/herdsman/sdk/daemon/v1beta1"
)

// site is what a browser and a daemon see of the pretended Google.
type site struct {
	*pretendGoogle
	email, nonce string // of the person who signs in next
	secret       string // of the client; it is demanded when it is not empty
}

func (s *site) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	const at = "https://accounts.google.com"
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_, _ = w.Write(s.json(map[string]any{"issuer": at, "authorization_endpoint": at + "/authorize", "token_endpoint": at + "/token", "jwks_uri": at + "/keys"}))
	case "/keys":
		http.ServeFile(w, r, filepath.Join(s.folder, "keys.json"))
	case "/token":
		if given := r.PostFormValue("client_secret"); s.secret != "" && given != s.secret {
			w.WriteHeader(http.StatusBadRequest)
			no := map[string]any{"error": "invalid_client", "error_description": "The provided client secret is invalid."}
			if given == "" {
				no = map[string]any{"error": "invalid_request", "error_description": "client_secret is missing."}
			}
			_, _ = w.Write(s.json(no))
			return
		}
		_, _ = w.Write(s.json(map[string]any{"id_token": s.token("1-a.apps.googleusercontent.com", s.email, s.nonce, s.key), "refresh_token": "refresh-1"}))
	default:
		http.NotFound(w, r)
	}
}

// adminsComputer is a daemon with a keychain in memory, in a folder of the test. Its only
// ways out are this machine and the pretended Google.
type adminsComputer struct {
	t                      *testing.T
	google                 *site
	program, home, private string
	link                   daemonv1beta1.CloudLinkService
}

func newAdminsComputer(t *testing.T, g *pretendGoogle, program string) *adminsComputer {
	t.Helper()
	google := &site{pretendGoogle: g}
	server := httptest.NewServer(google)
	t.Cleanup(server.Close)
	usual := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = usual })
	http.DefaultTransport = &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if host, _, _ := net.SplitHostPort(addr); host != "127.0.0.1" {
				return nil, errors.New("this test does not leave the machine")
			}
			return new(net.Dialer).DialContext(ctx, network, addr)
		},
		DialTLSContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "accounts.google.com:443" {
				return nil, errors.New("this test does not leave the machine")
			}
			return new(net.Dialer).DialContext(ctx, network, server.Listener.Addr().String())
		},
	}
	base, err := os.MkdirTemp("", "hp") // A socket's path has to be short.
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	c := &adminsComputer{t: t, google: google, program: program, home: filepath.Join(base, "h"), private: filepath.Join(base, "p")}
	if err := os.Mkdir(c.home, 0o700); err != nil {
		t.Fatal(err)
	}
	d := daemon.New(daemon.Config{Home: c.home, PrivateHome: c.private, Version: daemonVersion(), Secrets: &oidctest.Keychain{},
		Now:         func() time.Time { return time.Now().Add(g.ahead) },
		HerdrSocket: filepath.Join(base, "no-herdr.sock"), Procs: func() ([]daemon.Proc, error) { return nil, nil },
		Core: daemon.CoreConfig{Socket: filepath.Join(base, "no-core.sock"), App: noApp{}, AppHome: filepath.Join(base, "app"),
			Environ: []string{"PATH=/usr/bin:/bin", "HOME=" + c.home}, NoReconcile: true}})
	if err := d.Start(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- d.Serve(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	link, free, err := client.DialCloudLink(client.Options{Socket: daemon.SocketPath(c.private)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(free)
	c.link = link
	return c
}

// signIn does what herdsman cloud login does, with a person who agrees in the browser.
// The command itself would open the browser of whoever runs the test.
func (c *adminsComputer) signIn(address, email string) {
	c.t.Helper()
	if _, err := c.link.Logout(c.t.Context(), &daemonv1beta1.LogoutRequest{}); err != nil {
		c.t.Fatal(err)
	}
	began, err := c.link.BeginLogin(c.t.Context(), &daemonv1beta1.BeginLoginRequest{Address: address})
	if err != nil {
		c.t.Fatal(err)
	}
	open, err := url.Parse(began.GetSignInAddress())
	if err != nil {
		c.t.Fatal(err)
	}
	q := open.Query()
	c.google.email, c.google.nonce = email, q.Get("nonce")
	res, err := http.Get(q.Get("redirect_uri") + "?" + url.Values{"code": {"c"}, "state": q["state"]}.Encode())
	if err != nil {
		c.t.Fatal(err)
	}
	_ = res.Body.Close()
	got, err := c.link.FinishLogin(c.t.Context(), &daemonv1beta1.FinishLoginRequest{Attempt: began.GetAttempt()})
	if err != nil || got.GetLink().GetEmail() != email {
		c.t.Fatalf("%s signs in: %v, %v", email, got, err)
	}
}

// people runs the real herdsman cloud people.
func (c *adminsComputer) people(code int, texts []string, args ...string) string {
	c.t.Helper()
	return c.run(code, texts, append([]string{"people"}, args...)...)
}

// run runs the real herdsman cloud without a terminal.
func (c *adminsComputer) run(code int, texts []string, args ...string) string {
	c.t.Helper()
	cmd := exec.CommandContext(c.t.Context(), c.program, append([]string{"cloud"}, args...)...)
	cmd.Env = []string{"HOME=" + c.home, "HERDSMAN_PRIVATE_HOME=" + c.private, "PATH=/usr/bin:/bin"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	_ = cmd.Run()
	if got := cmd.ProcessState.ExitCode(); got != code {
		c.t.Errorf("%q ended with %d, want %d:\n%s%s", args, got, code, &out, &errs)
	}
	for _, text := range texts {
		if !strings.Contains(out.String()+errs.String(), text) {
			c.t.Errorf("%q lacks %q:\n%s%s", args, text, &out, &errs)
		}
	}
	return out.String()
}

// An admin looks after a second person with the real commands, against the real server.
func TestAnAdminEndsSomebodysAccessWithTheRealCommands(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	key, _ := receiptKey(t)
	folder, listen := filepath.Join(t.TempDir(), "cloud"), freePort(t)
	address := "http://" + listen
	where := cloudOptions(folder, key)
	args := append(append([]string{"cloud", "init"}, where...), cloudSettings...)
	if out, err := exec.Command(program, append(args, "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run := startCloud(t, program, append(where, "--listen", listen)...)
	defer func() {
		if t.Failed() {
			_ = run.Process.Kill()
			_ = run.Wait()
			t.Logf("the log:\n%s", run.log)
		}
	}()

	admin := newAdminsComputer(t, g, program)
	admin.people(1, []string{"nobody is signed in to a Cloud"})
	admin.signIn(address, "ada@example.org")
	bob, bobAtHome := g.computer(address, "bob@example.org"), g.computer(address, "bob@example.org")
	id := bob.enter().GetId()
	bobAtHome.enter()
	list := strings.Fields(admin.people(0, nil))
	if i := slices.Index(list, id); i < 3 || strings.Join(list[i-3:i], " ") != "bob@example.org no active" {
		t.Errorf("the list is %q", list)
	}

	// The next call of that person is refused, on every computer, and nobody else's is.
	var ended struct {
		OperationID string `json:"operation_id"`
		Operation   string `json:"operation"`
	}
	bob.isIn("before", true)
	if err := json.Unmarshal([]byte(admin.people(0, nil, "end-access", "bob@example.org", "--json")), &ended); err != nil {
		t.Fatal(err)
	}
	bob.isIn("after the end", false)
	bobAtHome.isIn("after the end", false)
	admin.people(0, []string{"ada@example.org"})
	g.pass(2 * time.Minute)
	bob.enter()
	admin.people(0, []string{"The Cloud recorded the order to end every sign-in of bob@example.org (" + id + ").", "That can be from before."}, "end-access", id, "--operation", ended.Operation)
	admin.people(1, []string{"on this attempt: this order was begun by another person"}, "end-access", id, "--operation", ended.OperationID+"@0123456789abcdef")
	bob.isIn("after the same order came again", true)

	// Each of these has nothing to change the second time, or never had. The Cloud takes them.
	revoked := "recorded the order to revoke the Cloud admin role of bob@example.org"
	admin.people(0, []string{revoked}, "dismiss-admin", "bob@example.org")
	admin.people(0, []string{"recorded the order to grant the Cloud admin role to bob@example.org"}, "make-admin", "bob@example.org")
	admin.people(0, []string{"recorded the order to grant"}, "make-admin", "bob@example.org")
	admin.people(0, []string{"bob@example.org  yes"})
	bob.isIn("as an admin", true)
	admin.people(0, []string{revoked}, "dismiss-admin", "bob@example.org")
	admin.people(0, []string{"bob@example.org  no"})
	bob.isIn("after the dismissal", true)
	admin.people(1, []string{"one has to stay"}, "dismiss-admin", "ada@example.org", "--yes")
	admin.people(1, []string{"has not been removed"}, "purge", id)
	admin.people(1, []string{"has not been removed"}, "take-back", id)
	for range 2 {
		admin.people(0, []string{"recorded the order to remove bob@example.org"}, "remove", "bob@example.org")
		admin.people(0, []string{"recorded the order to end every sign-in"}, "end-access", "bob@example.org")
	}
	bob.isIn("after the removal", false)
	g.pass(2 * time.Minute)
	if _, err := bob.signIn(g.key); cloud.CodeOf(err) != cloud.ProofRefused {
		t.Errorf("a removed person signs in: %v", err)
	}
	admin.people(0, []string{"may sign in again"}, "take-back", "bob@example.org")
	g.pass(2 * time.Minute)
	bob.enter()
	admin.people(0, nil, "remove", "bob@example.org")
	admin.people(1, []string{"there is no terminal to ask at"}, "purge", "bob@example.org")
	admin.people(0, []string{"bob@example.org"})
	admin.people(0, []string{"recorded the order to purge bob@example.org"}, "purge", "bob@example.org", "--yes")
	admin.people(0, []string{"recorded the order to purge"}, "purge", id, "--yes")
	if left := admin.people(0, []string{"(purged)"}); strings.Contains(left, "bob") {
		t.Errorf("after the purge the list is\n%s", left)
	}
	admin.people(1, []string{"one has to stay", "make-admin"}, "remove", "ada@example.org", "--yes")

	// Whoever is not an admin sees and ends nobody else.
	eve := g.computer(address, "eve@example.org")
	eveID := eve.enter().GetId()
	admin.signIn(address, "carol@example.org")
	if own := admin.people(0, []string{"carol@example.org"}); strings.Contains(own, "eve@") || strings.Contains(own, "ada@") {
		t.Errorf("carol sees\n%s", own)
	}
	admin.people(1, []string{"nobody whom you may see"}, "end-access", eveID)
	eve.isIn("after carol tried", true)
}
