package daemon

import (
	"errors"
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
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// containerOnCore starts a route whose harness is listed as a program that runs its
// tool in a container. policy is what the sandbox's policy says.
func containerOnCore(t *testing.T, policy error) (h *harness, u *usageHarness, id string, argv, env []string) {
	t.Helper()
	settings, u := usageSettings(t)
	settings.SandboxPrograms = []string{"claude"}
	h, w := newCoreHarnessWith(t, func(cfg *Config) {
		cfg.Usage = func() (*configv1.Usage, error) { return settings, nil }
		cfg.HoldUsage = true
	})
	w.Report = func(to launch.Reporting, _ string, args, env []string) (launch.Prepared, error) {
		s, err := attach.Attach(to.Service, attach.Start{Args: args, Env: env}, attach.Found{}, attach.Target{URL: to.URL, File: to.File, Container: to.Container}, os.ReadFile)
		return launch.Prepared{Start: func(secret string) ([]string, []string) { return s.Args, attach.WithContainerSecret(s.Env, secret) }}, errors.Join(err, policy)
	}
	signInFor(t, h.d, "acme", usageOrg(), "ada")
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
	if err := h.d.ops.Read(func(c store.Conn) (err error) {
		rows, err = store.Executions(c, repo, "harbor")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if argv := w.Execed(row.LaunchIntent); len(argv) > 0 {
			return h, u, row.ID, argv, w.ExecEnv(row.LaunchIntent)
		}
	}
	t.Fatal("nothing ran")
	return nil, nil, "", nil, nil
}

// reasons are those of the status about single agents.
func reasons(t *testing.T, d *Daemon) (out []string) {
	t.Helper()
	got, err := usageRPC{d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range got.GetNotCounted() {
		if n.GetAgent() != "" {
			out = append(out, n.GetReason())
		}
	}
	return out
}

func TestAContainerOnCoreReports(t *testing.T) {
	h, u, id, argv, env := containerOnCore(t, nil)
	at := slices.IndexFunc(env, func(v string) bool { return strings.HasPrefix(v, attach.ContainerVariable+"=") })
	if at < 0 || strings.Contains(strings.Join(env, "\n"), "OTEL") {
		t.Fatalf("%q", env)
	}
	_, secret, _ := strings.Cut(env[at], "=")
	if all := strings.Join(argv, " "); !strings.Contains(all, "http://host.docker.internal:") || strings.Contains(all, secret) || strings.Contains(all, "127.0.0.1") {
		t.Errorf("%q", argv)
	}
	if _, err := os.Stat(h.d.usageFile(id)); err == nil {
		t.Error("it has settings in a file, which is not in the container")
	}
	if got := reasons(t, h.d); len(got) != 1 || !strings.Contains(got[0], "nothing has come from it yet") || !strings.Contains(got[0], attach.ContainerVariable) {
		t.Errorf("%q", got)
	}
	if got := u.post(secret, "line", usagetest.ClaudeLine("x", 1, h.clock.Now())); got != http.StatusOK {
		t.Errorf("%d", got)
	}
	if got := reasons(t, h.d); len(got) != 0 {
		t.Errorf("after its first message: %q", got)
	}
}

func TestAContainerThatThePolicyKeepsInStartsAsItWas(t *testing.T) {
	h, _, id, argv, env := containerOnCore(t, errors.New("the policy says no"))
	if !slices.Equal(argv, []string{"/usr/local/bin/claude"}) || strings.Contains(strings.Join(env, "\n"), attach.ContainerVariable) {
		t.Errorf("%q", argv)
	}
	if got := reasons(t, h.d); !slices.Equal(got, []string{"the policy says no"}) || len(h.d.usage.sessions) != 0 {
		t.Errorf("%q", got)
	}
	// The reason goes with the session.
	all, err := storeRecords{h.d}.List(t.Context(), "", "")
	at := slices.IndexFunc(all, func(e runtime.Execution) bool { return e.ID == id })
	if err != nil || at < 0 {
		t.Fatal(err)
	}
	e := all[at]
	e.Desired = runtime.DesiredStopped
	if _, err := (storeRecords{h.d}).Put(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	if got := reasons(t, h.d); len(got) != 0 {
		t.Errorf("after its end: %q", got)
	}
}

func TestAProgramThatIsNotListedSaysWhatToDo(t *testing.T) {
	u := newUsageHarness(t)
	l := core.Launch{Execution: "e", AgentName: "a", Kind: "claude", Descriptor: launch.CoreDescriptor{Harness: []string{"/opt/claude-box"}}}
	if u.d.usageReporting(l) != nil || len(u.d.usage.uncounted.reasons) != 0 {
		t.Error("nobody is signed in")
	}
	u.signIn("ada")
	if u.d.usageReporting(l) != nil {
		t.Error("it reports")
	}
	if got := reasons(t, u.d); len(got) != 1 || !strings.Contains(got[0], "claude-box") || !strings.Contains(got[0], "usage.sandbox_programs") {
		t.Errorf("%q", got)
	}
}
