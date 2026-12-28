package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// authDaemon answers as the daemon does.
type authDaemon struct {
	needs   string // the secret that the provider demands
	state   string
	warning string
	err     error
	calls   []string
}

func (d *authDaemon) BeginLogin(context.Context, *daemonv1.AuthServiceBeginLoginRequest) (*daemonv1.AuthServiceBeginLoginResponse, error) {
	d.calls = append(d.calls, "begin")
	return &daemonv1.AuthServiceBeginLoginResponse{Attempt: "a1", Address: "https://id.example.org/authorize"}, d.err
}

func (d *authDaemon) FinishLogin(_ context.Context, r *daemonv1.AuthServiceFinishLoginRequest) (*daemonv1.AuthServiceFinishLoginResponse, error) {
	d.calls = append(d.calls, "finish")
	if r.GetClientSecret() != d.needs {
		return &daemonv1.AuthServiceFinishLoginResponse{NeedsClientSecret: true}, nil
	}
	return &daemonv1.AuthServiceFinishLoginResponse{Email: "ada@example.org"}, nil
}

func (d *authDaemon) Status(context.Context, *daemonv1.AuthServiceStatusRequest) (*daemonv1.AuthServiceStatusResponse, error) {
	return &daemonv1.AuthServiceStatusResponse{State: d.state, Email: "ada@example.org", Issuer: "https://id.example.org"}, d.err
}

func (d *authDaemon) Logout(context.Context, *daemonv1.AuthServiceLogoutRequest) (*daemonv1.AuthServiceLogoutResponse, error) {
	return &daemonv1.AuthServiceLogoutResponse{Warning: d.warning}, d.err
}

func runAuth(t *testing.T, d *authDaemon, file string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	a := authCLI{
		dial:   func() (daemonv1.AuthService, func(), error) { return d, func() {}, nil },
		tty:    func() (io.ReadWriteCloser, error) { return nil, errors.New("no terminal") },
		browse: func(address string) { d.calls = append(d.calls, "open "+address) },
		secret: func() (string, error) { return "PLANTED", nil },
		claude: func() (claudeAccount, bool) { return claudeAccount{}, false },
		file:   func() (string, error) { return file, nil },
	}
	code = a.run(t.Context(), args, &out, &errs)
	if text := out.String() + errs.String(); strings.Contains(text, "PLANTED") {
		t.Errorf("the secret is shown: %s", text)
	}
	return code, out.String(), errs.String()
}

func TestAuthSetupWritesAndSignsIn(t *testing.T) {
	file := filepath.Join(t.TempDir(), "herdsman", "config.toml")
	line := []string{"setup", "--domain", "example.org", "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none"}
	d := &authDaemon{needs: "PLANTED"}
	code, out, errs := runAuth(t, d, file, line...)
	if code != 0 || !strings.Contains(out, "Signed in as ada@example.org") || strings.Join(d.calls, ",") != "begin,open https://id.example.org/authorize,finish,finish" {
		t.Fatalf("%d, %s, %s, %v", code, out, errs, d.calls)
	}
	raw, err := os.ReadFile(file)
	if err != nil || strings.Contains(string(raw), "PLANTED") {
		t.Fatalf("%s, %v", raw, err)
	}
	for _, want := range []string{"enabled = true", "example.org", "c1", "https://reports.example.org"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("no %s in:\n%s", want, raw)
		}
	}
	// The settings stay when the sign-in fails, and the message says so.
	if code, _, errs := runAuth(t, &authDaemon{err: errors.New("broken")}, file, line...); code != 1 || !strings.Contains(errs, "settings are saved") {
		t.Errorf("%d, %s", code, errs)
	}
	raw, _ = os.ReadFile(file)
	// A bad value changes nothing and signs nobody in.
	d = &authDaemon{}
	line[6] = "http://reports.example.org"
	if code, _, _ := runAuth(t, d, file, line...); code != 2 || len(d.calls) != 0 {
		t.Errorf("%d, %v", code, d.calls)
	}
	if now, _ := os.ReadFile(file); string(now) != string(raw) {
		t.Errorf("the settings changed:\n%s", now)
	}
}

func TestAuthStatusLogoutAndFailures(t *testing.T) {
	for state, want := range map[string]struct {
		code int
		text string
	}{"signed_in": {0, "Signed in as ada"}, "signed_out": {1, "Nobody"}, "ended": {1, "herdsman auth login"}} {
		if code, out, _ := runAuth(t, &authDaemon{state: state}, "", "status"); code != want.code || !strings.Contains(out, want.text) {
			t.Errorf("%s: %d, %s", state, code, out)
		}
	}
	if code, out, _ := runAuth(t, &authDaemon{state: "ended"}, "", "status", "--json"); code != 1 || !strings.Contains(out, `"state":"ended"`) {
		t.Errorf("%d, %s", code, out)
	}
	if code, out, errs := runAuth(t, &authDaemon{warning: "no answer"}, "", "logout"); code != 0 || !strings.Contains(out, "Signed out") || !strings.Contains(errs, "no answer") {
		t.Errorf("%d, %s, %s", code, out, errs)
	}
	for _, verb := range []string{"login", "status", "logout"} {
		if code, _, errs := runAuth(t, &authDaemon{err: errors.New("broken")}, "", verb); code != 1 || !strings.Contains(errs, "broken") {
			t.Errorf("%s: %d, %s", verb, code, errs)
		}
	}
	for _, args := range [][]string{nil, {"lgoin"}, {"login", "x"}, {"logout", "--json"}} {
		if code, _, _ := runAuth(t, &authDaemon{}, "", args...); code != 2 {
			t.Errorf("%q: %d", args, code)
		}
	}
}

func TestTheClientFileAnswersForTheSecret(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	google := write("client.json", `{"installed":{"client_id":"c9","client_secret":"PLANTED9"}}`)
	settings := filepath.Join(dir, "config.toml")
	line := []string{"setup", "--domain", "example.org", "--client-file", google, "--endpoint", "https://reports.example.org", "--company-accounts", "none"}
	code, out, errs := runAuth(t, &authDaemon{needs: "PLANTED9"}, settings, line...)
	raw, _ := os.ReadFile(settings)
	if code != 0 || !strings.Contains(string(raw), "c9") || strings.Contains(string(raw), "PLANTED") {
		t.Errorf("%d, %s, %s, %s", code, out, errs, raw)
	}
	if code, _, errs := runAuth(t, &authDaemon{needs: "PLANTED9"}, "", "login", "--client-file", google); code != 0 {
		t.Errorf("%d, %s", code, errs)
	}
	for _, path := range []string{write("text", "PLANTED"), write("web.json", `{"web":{"client_id":"PLANTED"}}`), dir, filepath.Join(dir, "none")} {
		if code, _, _ := runAuth(t, &authDaemon{}, "", "login", "--client-file", path); code != 1 {
			t.Errorf("%s: %d", path, code)
		}
	}
	if code, _, _ := runAuth(t, &authDaemon{}, settings, append(line, "--client-id", "other")...); code != 2 {
		t.Errorf("another client: %d", code)
	}
}
