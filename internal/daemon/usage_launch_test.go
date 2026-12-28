package daemon

import (
	"bytes"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/runtime/core/coretest"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/toolfiles"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// startOnCore starts a route and returns the execution that ran first.
func startOnCore(t *testing.T, settings *configv1.Usage, signedIn bool, meanwhile func(*Daemon)) (*harness, *coretest.World, store.Execution) {
	t.Helper()
	h, w := newCoreHarnessWith(t, func(cfg *Config) {
		cfg.Usage = func() (*configv1.Usage, error) { return settings, nil }
	})
	w.Report = func(to launch.Reporting, _ string, args, env []string) (launch.Prepared, error) {
		s, err := attach.Attach(to.Service, attach.Start{Args: args, Env: env}, attach.Found{}, attach.Target{URL: to.URL, File: to.File}, os.ReadFile)
		if meanwhile != nil {
			meanwhile(h.d)
		}
		return launch.Prepared{
			Start:   func(secret string) ([]string, []string) { return s.Args, attach.WithSecret(to.Service, s.Env, secret) },
			Discard: func() { _ = os.Remove(to.File) },
		}, errors.Join(err, toolfiles.Write(to.File, s.Settings))
	}
	if signedIn {
		if err := store.SignInUsage(h.d.acctDB, store.UsagePerson{Issuer: "https://id.example", Subject: "ada", SignedIn: h.clock.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	h.d.checkUsage()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	w.OpenApp()
	c := routeClient(t, h)
	if _, err := c.Route.Up(t.Context(), coreUp(repo)); err != nil {
		t.Fatal(err)
	}
	waitHalt(t, c, repo)
	var rows []store.Execution
	if err := h.d.ops.Read(func(c store.Conn) error {
		var err error
		rows, err = store.Executions(c, repo, "harbor")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if len(w.Execed(row.LaunchIntent)) > 0 {
			return h, w, row
		}
	}
	t.Fatal("nothing ran")
	return nil, nil, store.Execution{}
}

const headersVariable = "OTEL_EXPORTER_OTLP_METRICS_HEADERS=x-herdsman-session="

func usageSettings(t *testing.T) (*configv1.Usage, *usageHarness) {
	t.Helper()
	u := &usageHarness{harness: &harness{t: t}, port: freePort(t)}
	enabled, port := true, int32(u.port)
	return &configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Services: []string{"claude"}}, u
}

func TestAStartOnCoreReportsUntilItEnds(t *testing.T) {
	settings, u := usageSettings(t)
	h, w, row := startOnCore(t, settings, true, nil)
	env := w.ExecEnv(row.LaunchIntent)
	at := slices.IndexFunc(env, func(v string) bool { return strings.HasPrefix(v, headersVariable) })
	if at < 0 {
		t.Fatalf("it does not report: %q", w.Execed(row.LaunchIntent))
	}
	secret := strings.TrimPrefix(env[at], headersVariable)
	line := usagetest.ClaudeLine("x", 1, h.clock.Now())
	if got := u.post(secret, "line", line); got != http.StatusOK {
		t.Errorf("its line: %d", got)
	}
	// The secret is in no file of the daemon, and no argument.
	if strings.Contains(strings.Join(w.Execed(row.LaunchIntent), " "), secret) {
		t.Error("the secret is in the arguments")
	}
	if err := filepath.WalkDir(h.dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || !e.Type().IsRegular() {
			return nil
		}
		if raw, err := os.ReadFile(path); err == nil && bytes.Contains(raw, []byte(secret)) {
			t.Errorf("the secret is in %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	file := h.d.usageFile(row.ID)
	if !slices.Contains(w.Execed(row.LaunchIntent), file) {
		t.Errorf("its settings are not in %s: %q", file, w.Execed(row.LaunchIntent))
	}
	// A start of the daemon keeps what runs, and removes what does not.
	stray := h.d.usageFile(runtime.NewExecutionID())
	other := h.d.usageFile(strings.Repeat("a", 36))
	if err := errors.Join(os.WriteFile(stray, nil, 0o600), os.WriteFile(other, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	h.d.sweepUsageFiles()
	if _, err := os.Stat(file); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(stray); err == nil {
		t.Error("a file that nobody uses is still there")
	}
	// A stop by herdsman ends it.
	p := h.d.coreRT().provider(w.Core.Socket)
	if _, err := p.Stop(t.Context(), runtime.Target{ExecutionID: row.ID}); err != nil {
		t.Fatal(err)
	}
	if got := u.post(secret, "line", line); got != http.StatusNotFound {
		t.Errorf("after its end: %d", got)
	}
	if _, err := os.Stat(file); err == nil {
		t.Error("its settings are still there")
	}
}

func TestAStartIsAsItWasWithoutReporting(t *testing.T) {
	off, _ := usageSettings(t)
	off.Enabled = nil
	nobody, _ := usageSettings(t)
	other, _ := usageSettings(t)
	other.Services = []string{"codex"}
	for name, c := range map[string]struct {
		settings *configv1.Usage
		signedIn bool
	}{"off": {off, true}, "nobody signed in": {nobody, false}, "another service": {other, true}} {
		t.Run(name, func(t *testing.T) {
			_, w, row := startOnCore(t, c.settings, c.signedIn, nil)
			if got := w.Execed(row.LaunchIntent); !slices.Equal(got, []string{"/usr/local/bin/claude"}) {
				t.Errorf("%q", got)
			}
			if env := strings.Join(w.ExecEnv(row.LaunchIntent), "\n"); strings.Contains(env, "OTEL") {
				t.Errorf("%s", env)
			}
		})
	}
}

func TestAProgramAroundTheToolDoesNotReport(t *testing.T) {
	for _, c := range []struct {
		program    string
		containers []string
		want       bool
	}{
		{"/usr/local/bin/claude", nil, true},
		{"/usr/local/bin/claude", []string{"claude-box"}, true},
		{"/usr/local/bin/claude-box", nil, false},
		{"/usr/local/bin/claude", []string{"claude"}, false},
		{"/usr/local/bin/claude", []string{"/usr/local/bin/claude"}, false},
	} {
		l := core.Launch{Kind: "claude", Descriptor: launch.CoreDescriptor{Harness: []string{c.program}}}
		if got := startsTool(l, c.containers); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// The name of the private home is not a pattern: the sweep stays in its own.
func TestTheSweepStaysInItsOwnHome(t *testing.T) {
	root := t.TempDir()
	d := &Daemon{cfg: Config{PrivateHome: filepath.Join(root, "acct[1]")}}
	other := (&Daemon{cfg: Config{PrivateHome: filepath.Join(root, "acct1")}}).usageFile(runtime.NewExecutionID())
	if err := errors.Join(os.MkdirAll(filepath.Dir(other), 0o700), os.WriteFile(other, nil, 0o600)); err != nil {
		t.Fatal(err)
	}
	d.sweepUsageFiles()
	if _, err := os.Stat(other); err != nil {
		t.Error(err)
	}
}

// The tool is ready for the port of before, where another program can listen now.
func TestAStartDoesNotReportToAPortOfBefore(t *testing.T) {
	settings, _ := usageSettings(t)
	h, w, row := startOnCore(t, settings, true, func(d *Daemon) {
		port := int32(freePort(t))
		settings.ReceiverPort = &port
		d.checkUsage()
	})
	if got := w.Execed(row.LaunchIntent); !slices.Equal(got, []string{"/usr/local/bin/claude"}) {
		t.Errorf("%q", got)
	}
	if len(h.d.usage.sessions) != 0 {
		t.Error("a session began")
	}
	if _, err := os.Stat(h.d.usageFile(row.ID)); err == nil {
		t.Error("its settings are still there")
	}
}
