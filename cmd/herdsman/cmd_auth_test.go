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

	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// authDaemon answers as the daemon does.
type authDaemon struct {
	needs   string // the secret that the provider demands
	state   string
	warning string
	err     error
	calls   []string
	begun   *daemonv1.AuthServiceBeginLoginRequest

	org              string // the one that it chooses
	waiting, deleted *daemonv1.AuthReports
	personalOn       *bool
	lost             error  // of a question for the status
	broken           error  // of a sign-in that does not work in the end
	shownAtBrowse    string // what the person had read when the browser opened
}

func (d *authDaemon) BeginLogin(_ context.Context, r *daemonv1.AuthServiceBeginLoginRequest) (*daemonv1.AuthServiceBeginLoginResponse, error) {
	d.begun = r
	d.calls = append(d.calls, "begin")
	return &daemonv1.AuthServiceBeginLoginResponse{Attempt: "a1", Address: "https://id.example.org/authorize", Org: d.org, Waiting: d.waiting, PersonalOn: d.personalOn}, d.err
}

func (d *authDaemon) FinishLogin(_ context.Context, r *daemonv1.AuthServiceFinishLoginRequest) (*daemonv1.AuthServiceFinishLoginResponse, error) {
	d.calls = append(d.calls, "finish")
	if r.GetClientSecret() != d.needs {
		return &daemonv1.AuthServiceFinishLoginResponse{NeedsClientSecret: true}, nil
	}
	return &daemonv1.AuthServiceFinishLoginResponse{Email: "ada@example.org", Deleted: d.deleted}, d.broken
}

func (d *authDaemon) CancelLogin(context.Context, *daemonv1.AuthServiceCancelLoginRequest) (*daemonv1.AuthServiceCancelLoginResponse, error) {
	d.calls = append(d.calls, "cancel")
	return &daemonv1.AuthServiceCancelLoginResponse{}, nil
}

func (d *authDaemon) Status(context.Context, *daemonv1.AuthServiceStatusRequest) (*daemonv1.AuthServiceStatusResponse, error) {
	res := &daemonv1.AuthServiceStatusResponse{}
	if d.state != "" {
		res.SignIns = []*daemonv1.AuthSignIn{{Org: "first", State: "signed_in", Email: "bob@example.org"}, {Org: "acme", State: d.state, Email: "ada@example.org", Issuer: "https://id.example.org"}}
	}
	return res, errors.Join(d.err, d.lost)
}

func (d *authDaemon) Logout(_ context.Context, r *daemonv1.AuthServiceLogoutRequest) (*daemonv1.AuthServiceLogoutResponse, error) {
	return &daemonv1.AuthServiceLogoutResponse{Warning: d.warning, Org: r.GetOrg()}, d.err
}

func runAuth(t *testing.T, d *authDaemon, file string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	a := authCLI{
		dial:   func() (daemonv1.AuthService, func(), error) { return d, func() {}, nil },
		tty:    func() (io.ReadWriteCloser, error) { return nil, errors.New("no terminal") },
		browse: func(address string) { d.calls, d.shownAtBrowse = append(d.calls, "open "+address), out.String() },
		secret: func(context.Context) (string, error) {
			if d.needs == "" {
				return "", errors.New("no secret was given")
			}
			return "PLANTED", nil
		},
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
	if d.begun.GetOrg() != "example-org" || d.begun.GetClientId() != "c1" || d.begun.GetIssuer() != defaultIssuer {
		t.Errorf("%v", d.begun)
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
	if code, _, errs := runAuth(t, &authDaemon{err: errors.New("broken")}, file, line...); code != 1 || !strings.Contains(errs, "herdsman auth login --org example-org") {
		t.Errorf("%d, %s", code, errs)
	}
	// Another organisation takes nothing away from the first.
	other := []string{"setup", "--domain", "other.example", "--client-id", "c2", "--endpoint", "https://a.example,https://b.example", "--company-accounts", "claude:x,claude:y"}
	if code, _, errs := runAuth(t, &authDaemon{}, file, other...); code != 0 {
		t.Fatal(errs)
	}
	settings, err := config.Load(config.Options{UserDir: filepath.Dir(file), Environ: []string{}})
	if err != nil {
		t.Fatal(err)
	}
	first, second := settings.Config.GetUsage().GetOrgs()["example-org"], settings.Config.GetUsage().GetOrgs()["other-example"]
	if first.GetClientId() != "c1" || len(first.GetEndpoints()) != 1 || second.GetClientId() != "c2" || len(second.GetEndpoints()) != 2 || len(second.GetCompanyAccounts()) != 2 {
		t.Errorf("%v, %v", first, second)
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

// A name that is made from the domain can be another organisation's already.
func TestAuthSetupTakesNoNameOfAnother(t *testing.T) {
	long := strings.Repeat("a", 45)
	setup := func(file, domain string, more ...string) (int, string, *authDaemon) {
		t.Helper()
		d := &authDaemon{}
		code, _, errs := runAuth(t, d, file, append([]string{"setup", "--domain", domain, "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none"}, more...)...)
		return code, errs, d
	}
	for name, c := range map[string][2]string{"a dot and a dash": {"a.b.example", "a-b.example"}, "a cut": {long + ".example", long + ".example.org"}} {
		file := filepath.Join(t.TempDir(), "config.toml")
		if code, errs, _ := setup(file, c[0]); code != 0 {
			t.Fatal(errs)
		}
		before, _ := os.ReadFile(file)
		code, errs, d := setup(file, c[1])
		now, _ := os.ReadFile(file)
		if code != 2 || string(now) != string(before) || len(d.calls) != 0 || !strings.Contains(errs, "herdsman auth setup --domain "+c[1]+" ") || !strings.Contains(errs, "--org <name>") {
			t.Errorf("%s: %d, %s, %v\n%s", name, code, errs, d.calls, now)
		}
		// The same organisation can be set up again, and a chosen name counts.
		if code, errs, _ := setup(file, c[0], "--services", "codex"); code != 0 {
			t.Errorf("%s: again: %s", name, errs)
		}
		if code, errs, _ := setup(file, c[1], "--org", "second"); code != 0 {
			t.Errorf("%s: with a name: %s", name, errs)
		}
		if code, errs, _ := setup(file, c[1], "--org", orgOf(c[0])); code != 0 {
			t.Errorf("%s: a new domain for a chosen name: %s", name, errs)
		}
	}
}

// What the settings refuse as a whole is found before anything is written.
func TestAuthSetupSaysThatNothingChanged(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.toml")
	broken := "# mine\n[usage.orgs.first]\nendpoints = [\"http://reports.example.org\"]\n"
	writeConfig(t, file, broken)
	d := &authDaemon{}
	code, _, errs := runAuth(t, d, file, "setup", "--domain", "example.org", "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none")
	now, _ := os.ReadFile(file)
	if code != 1 || string(now) != broken || len(d.calls) != 0 || !strings.Contains(errs, "usage.orgs.first.endpoints") || !strings.Contains(errs, "The settings were not changed") {
		t.Errorf("%d, %s, %v\n%s", code, errs, d.calls, now)
	}
}

func TestAuthStatusLogoutAndFailures(t *testing.T) {
	for state, want := range map[string]struct {
		code int
		text string
	}{"signed_in": {0, "acme: signed in as ada"}, "signed_out": {1, "acme: nobody"}, "ended": {1, "herdsman auth login --org acme"}, "not_set_up": {1, "herdsman auth logout --org acme"}, "": {1, "herdsman auth setup"}} {
		if code, out, _ := runAuth(t, &authDaemon{state: state}, "", "status"); code != want.code || !strings.Contains(out, want.text) {
			t.Errorf("%s: %d, %s", state, code, out)
		}
	}
	if code, out, _ := runAuth(t, &authDaemon{state: "ended"}, "", "status", "--json"); code != 1 || !strings.Contains(out, `"org":"acme","state":"ended"`) {
		t.Errorf("%d, %s", code, out)
	}
	if code, out, errs := runAuth(t, &authDaemon{warning: "no answer"}, "", "logout", "--org", "acme"); code != 0 || !strings.Contains(out, "Signed out of acme") || !strings.Contains(errs, "no answer") {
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
	d := &authDaemon{needs: "PLANTED9"}
	runAuth(t, d, "", "login", "--org", "acme", "--client-file", google)
	if d.begun.GetClientId() != "c9" || d.begun.GetOrg() != "acme" {
		t.Errorf("the daemon cannot see whose secret it is: %v", d.begun)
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

// An empty variable of a script is no wish to go without the file.
func TestAnEmptyClientFileIsRefused(t *testing.T) {
	setup := []string{"setup", "--domain", "example.org", "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none"}
	for _, line := range [][]string{{"login"}, setup} {
		for _, empty := range [][]string{{"--client-file", ""}, {"--client-file="}} {
			d, settings := &authDaemon{}, filepath.Join(t.TempDir(), "config.toml")
			code, out, errs := runAuth(t, d, settings, append(slices.Clone(line), empty...)...)
			if want := "herdsman auth " + line[0] + ": --client-file needs a path\n"; code != 2 || out != "" || errs != want {
				t.Errorf("%s %q: %d, %q, %q", line[0], empty, code, out, errs)
			}
			if _, err := os.Stat(settings); !errors.Is(err, os.ErrNotExist) || len(d.calls) != 0 {
				t.Errorf("%s %q: the settings: %v, the daemon heard %q", line[0], empty, err, d.calls)
			}
		}
	}
}

func TestTheAuthCommandsExplainAnOlderDaemon(t *testing.T) {
	inUsualFolder(t)
	setup := []string{"setup", "--domain", "example.org", "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none"}
	for _, line := range [][]string{{"login"}, {"status"}, {"status", "--json"}, {"logout"}, setup} {
		d := &authDaemon{err: rpc.Errorf(rpc.Unimplemented, "no such procedure: x")}
		code, _, errs := runAuth(t, d, filepath.Join(t.TempDir(), "config.toml"), line...)
		if code != 1 || !strings.Contains(errs, "herdsman daemon restart") || strings.Contains(errs, "no such procedure") {
			t.Errorf("%q: %d, %s", line, code, errs)
		}
	}
}

func TestAnInterruptEndsTheQuestionForTheSecret(t *testing.T) {
	never, w := io.Pipe()
	defer w.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readSecret(ctx, never); err == nil {
		t.Error("it goes on")
	}
	if got, err := readSecret(t.Context(), strings.NewReader(" s3 \n")); err != nil || got != "s3" {
		t.Errorf("%q, %v", got, err)
	}
	// The sign-in that waited for it is stopped too.
	d := &authDaemon{needs: "another"}
	a := authCLI{browse: func(string) {}, secret: func(context.Context) (string, error) { return "", errors.New("stopped") }}
	if err := a.login(t.Context(), d, &daemonv1.AuthServiceBeginLoginRequest{}, io.Discard); err == nil || strings.Join(d.calls, ",") != "begin,finish,cancel" {
		t.Errorf("%v, %v", err, d.calls)
	}
}

// Another claim with the same text says nothing about the domain.
func TestOnlyTheDomainsClaimSaysWhoseNameItIs(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.toml")
	before := "[usage.orgs.a-b-example.required_claims]\nhd = \"a.b.example\"\naud = \"a-b.example\"\n"
	if err := os.WriteFile(file, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errs := runAuth(t, &authDaemon{}, file, "setup", "--domain", "a-b.example", "--client-id", "c1", "--endpoint", "https://reports.example.org", "--company-accounts", "none")
	if now, _ := os.ReadFile(file); code != 2 || string(now) != before {
		t.Errorf("%d, %s\n%s", code, errs, now)
	}
}
