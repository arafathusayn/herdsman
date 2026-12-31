package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity/keyring"
	"github.com/arafathusayn/herdsman/internal/usage/doctor"
	"github.com/arafathusayn/herdsman/internal/usage/doctor/checks"
	"github.com/arafathusayn/herdsman/sdk/config"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

type doctorCheck struct{ found []doctor.Finding }

func (doctorCheck) Name() string                            { return "collector" }
func (c doctorCheck) Look(context.Context) []doctor.Finding { return c.found }

func doctorCall(t *testing.T, found []doctor.Finding, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	was := usageChecks
	defer func() { usageChecks = was }()
	usageChecks = func() []doctor.Check { return []doctor.Check{doctorCheck{found}} }
	var out, errs bytes.Buffer
	code = runUsage(append([]string{"doctor"}, args...), strings.NewReader(""), &out, &errs)
	return code, out.String(), errs.String()
}

func TestUsageDoctorSaysWhatToRunNext(t *testing.T) {
	good := doctor.Finding{Org: "acme", Address: "https://a.example", State: doctor.OK, Detail: "it takes the reports"}
	skip := doctor.Finding{State: doctor.Skipped, Detail: "nothing to look at"}
	bad := doctor.Finding{Org: "other", State: doctor.Failed, Detail: "nobody\x1b[2J\n is\u009b signed in", Next: "herdsman auth login --org other"}
	if code, out, _ := doctorCall(t, []doctor.Finding{good, skip}); code != 0 || out != "ok       collector acme https://a.example: it takes the reports\nskipped  collector: nothing to look at\n" {
		t.Errorf("%d\n%s", code, out)
	}
	code, out, _ := doctorCall(t, []doctor.Finding{good, bad})
	if code != 1 || !strings.HasSuffix(out, "\n         next: herdsman auth login --org other\n") || strings.ContainsAny(out, "\x1b\u009b") || strings.Count(out, "\n") != 3 {
		t.Errorf("%d\n%s", code, out)
	}
	code, out, _ = doctorCall(t, []doctor.Finding{good, bad}, "--json")
	var got usageDoctorReport
	if err := json.Unmarshal([]byte(out), &got); err != nil || code != 1 || got.OK || len(got.Checks) != 2 || got.Checks[1].Next != bad.Next || got.Checks[1].Check != "collector" || strings.ContainsAny(out, "\x1b\u009b") {
		t.Errorf("%d, %v\n%s", code, err, out)
	}
	for _, args := range [][]string{{"now"}, {"--org", "acme"}} {
		if code, out, errs := doctorCall(t, nil, args...); code != 2 || out != "" || errs == "" {
			t.Errorf("%q: %d %q %q", args, code, out, errs)
		}
	}
}

// The settings of a real file, each broken in one way. No value of them is shown.
func TestUsageDoctorReadsTheSettings(t *testing.T) {
	const whole = "[usage]\nenabled = true\nsandbox_programs = [\"box\"]\n[usage.orgs.acme]\nissuer = \"https://id.example.org\"\nclient_id = \"c\"\nendpoints = [\"https://a.example\"]\nservices = [\"claude\"]\n[usage.orgs.acme.required_claims]\nhd = \"example.org\"\n"
	read := func(text string, change func(*config.Options)) (checks.Settings, string, error) {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		if text != "" {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		opts := config.Options{UserDir: dir, Environ: []string{"HOME=" + dir}}
		if change != nil {
			change(&opts)
		}
		s, err := usageSettings(opts)
		return s, path, err
	}
	s, path, err := read(whole, nil)
	if err != nil || s.Path != path || s.Digest == "" || s.Named || !s.Enabled || s.Port != 14318 || len(s.Orgs) != 1 || s.Orgs[0].Name != "acme" || s.Orgs[0].Claims["hd"] != "example.org" || !slices.Equal(s.Containers, []string{"box"}) {
		t.Fatalf("%+v, %v", s, err)
	}
	if s, path, err = read("", nil); err != nil || s.Path != path || len(s.Orgs) != 0 {
		t.Errorf("no file: %+v, %v", s, err)
	}
	broken := func(name string, err error) *checks.SettingsError {
		t.Helper()
		out, ok := errors.AsType[*checks.SettingsError](err)
		if !ok || out.Why == "" || strings.Contains(err.Error()+out.Why, "hunter2") {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	_, path, err = read(whole+"[usage.orgs.other]\nclient_secret = \"hunter2\"\n", nil)
	if e := broken("a secret", err); !e.Secret || e.Path != path || e.Variables != nil {
		t.Errorf("%+v", e)
	}
	_, path, err = read("[usage]\nenabled = \"hunter2\"\n", nil)
	if e := broken("not valid", err); e.Secret || e.Path != path {
		t.Errorf("%+v", e)
	}
	_, _, err = read(whole, func(o *config.Options) { o.Environ = append(o.Environ, "HERDSMAN_USAGE__ENABLED=hunter2") })
	if e := broken("the environment", err); !slices.Equal(e.Variables, []string{"HERDSMAN_USAGE__ENABLED"}) {
		t.Errorf("%+v", e)
	}
	// Such a name can be anybody's text, and a shell cannot unset each of them.
	for _, pair := range []string{"HERDSMAN_USAGE__ORGS__acme__REQUIRED_CLAIMS__hunter2@example.org=email", "HERDSMAN_USAGE__hunter2=1", "HERDSMAN_USAGE__RECEIVER-PORT=1"} {
		_, _, err = read(whole, func(o *config.Options) { o.Environ = append(o.Environ, pair) })
		if e := broken(pair, err); !e.Unnamed || len(e.Variables) != 0 {
			t.Errorf("%s: %+v", pair, e)
		}
	}
	repo := t.TempDir()
	inside := filepath.Join(repo, "herdsman.config.toml")
	for _, text := range []string{"[usage]\nenabled = true\n", "[branch]\nhunter2\n", "[schema]\nversion = \"hunter2\"\n", "[policy]\nhunter2 = 1\n"} {
		if err := errors.Join(os.MkdirAll(filepath.Join(repo, ".git"), 0o700), os.WriteFile(inside, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
		_, _, err = read(whole, func(o *config.Options) { o.RepoRoot = repo })
		if e := broken("a repository", err); e.Path != inside {
			t.Errorf("%+v", e)
		}
	}
	named := filepath.Join(t.TempDir(), "mine.toml")
	if err := os.WriteFile(named, []byte(whole), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, _, err := read("", func(o *config.Options) { o.Environ = append(o.Environ, "HERDSMAN_CONFIG="+named) }); err != nil || s.Files["usage.enabled"] != named || !s.Named {
		t.Errorf("a file that is named: %+v, %v", s, err)
	}
	if err := os.WriteFile(named, []byte("[usage]\nreceiver_port = 14400\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, path, err := read(whole, func(o *config.Options) { o.Environ = append(o.Environ, "HERDSMAN_CONFIG="+named) }); err != nil || s.Path != path || !s.Named ||
		s.Files["usage.receiver_port"] != named || s.Files["usage.sandbox_programs"] != path || s.Files["usage.orgs.acme.endpoints"] != path || len(s.Joined) != 0 {
		t.Errorf("two files: %+v, %v", s, err)
	}
	if err := os.WriteFile(named, []byte("[usage]\nsandbox_programs = [\"other\"]\n[usage.orgs.acme]\nendpoints = [\"https://b.example\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, _, err := read(whole, func(o *config.Options) { o.Environ = append(o.Environ, "HERDSMAN_CONFIG="+named) }); err != nil || len(s.Orgs[0].Endpoints) != 2 ||
		!s.Joined["usage.sandbox_programs"] || !s.Joined["usage.orgs.acme.endpoints"] || s.Joined["usage.orgs.acme.services"] {
		t.Errorf("lists of two files: %+v, %v", s, err)
	}
}

func TestUsageDoctorNamesTheCommandsOfItsFolder(t *testing.T) {
	t.Setenv("HERDSMAN_STATE_DIR", "/srv/state")
	for _, check := range systemUsageChecks() {
		if c, ok := check.(checks.ReceiverCheck); ok {
			if !strings.HasPrefix(c.Status, "HERDSMAN_STATE_DIR=/srv/state ") || !strings.HasSuffix(c.Status, " daemon status") || !strings.HasPrefix(c.Start, "HERDSMAN_STATE_DIR=/srv/state ") || !strings.HasSuffix(c.Start, " daemon run") || !strings.Contains(c.Note, "with the same environment") {
				t.Errorf("%q, %q, %q", c.Status, c.Start, c.Note)
			}
			return
		}
	}
	t.Error("no receiver")
}

func TestUsageDoctorKnowsWhyTheDaemonDoesNotAnswer(t *testing.T) {
	ask := func(d *usageDaemon, installed bool) error {
		_, err := askUsageStatus(t.Context(), func() (daemonv1.UsageService, func(), error) { return d, func() {}, nil }, func() bool {
			if _, down := errors.AsType[*rpc.NotRunningError](d.err); !down {
				t.Error("the installation is looked up although the daemon answers")
			}
			return installed
		})
		return err
	}
	down := &usageDaemon{err: &rpc.NotRunningError{Err: os.ErrNotExist}}
	if err := ask(down, true); !errors.Is(err, checks.ErrDown) {
		t.Errorf("down: %v", err)
	}
	if err := ask(down, false); !errors.Is(err, checks.ErrNotInstalled) {
		t.Errorf("not installed: %v", err)
	}
	if err := ask(&usageDaemon{err: rpc.Errorf(rpc.Unimplemented, "no such method")}, true); !errors.Is(err, checks.ErrOtherVersion) {
		t.Errorf("no service: %v", err)
	}
	if err := ask(&usageDaemon{status: &daemonv1.UsageServiceStatusResponse{Enabled: true}}, true); !errors.Is(err, checks.ErrOtherVersion) {
		t.Errorf("one that does not name its settings: %v", err)
	}
	if err := ask(&usageDaemon{err: errors.New("x")}, true); err == nil || errors.Is(err, checks.ErrDown) {
		t.Errorf("%v", err)
	}
}

func TestUsageDoctorAsksTheMachine(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"issuer":"https://other.example"}`))
	}))
	defer other.Close()
	if err := reachProvider(t.Context(), other.URL); !errors.Is(err, checks.ErrOtherIssuer) {
		t.Errorf("another issuer: %v", err)
	}
	other.Close()
	if err := reachProvider(t.Context(), other.URL); err == nil || errors.Is(err, checks.ErrOtherIssuer) {
		t.Errorf("nobody is there: %v", err)
	}
	at := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, has := r.Header["Authorization"]; has {
			t.Error("a token")
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer at.Close()
	if status, err := askCollector(t.Context(), at.URL); status != http.StatusUnauthorized || err != nil {
		t.Errorf("a collector: %d, %v", status, err)
	}
	secure := httptest.NewTLSServer(http.NotFoundHandler())
	defer secure.Close()
	if _, err := askCollector(t.Context(), secure.URL); !errors.Is(err, checks.ErrCertificate) {
		t.Errorf("a certificate that nobody knows: %v", err)
	}
	locked := keyring.Store{OS: "darwin", Run: func(context.Context, string, string, ...string) (string, string, int, error) { return "", "", 36, nil }}
	if err := probeKeychain(func() (keyring.Store, error) { return locked, nil })(t.Context()); !errors.Is(err, checks.ErrLocked) {
		t.Errorf("a locked keychain: %v", err)
	}
	if port, err := freeReceiverPort(); err != nil || port <= int(config.DefaultUsageReceiverPort) {
		t.Errorf("port %d, %v", port, err)
	}
	if out, err := programOutput(t.Context(), "sh", "-c", "echo no; exit 3"); err == nil || out != "no\n" {
		t.Errorf("an exit code: %q, %v", out, err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := programOutput(ctx, "sleep", "60"); err == nil {
		t.Error("a program that hangs did well")
	}
}

// The answers of usage status and usage show have an email and whole addresses, so the
// skill leaves them to the person.
func TestTheSkillGetsNoWholeAddress(t *testing.T) {
	data, err := os.ReadFile("../../skills/herdsman/references/usage.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| `status` | Run `herdsman usage doctor --json`", "- Never run `herdsman usage status`, `herdsman usage show` or `herdsman auth status` yourself",
		"Some sessions are not counted; `herdsman usage status` lists them", "with the same `org`, `address`, `detail` and `next`"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("it does not say: %s", want)
		}
	}
}
