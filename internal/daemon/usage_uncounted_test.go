package daemon

import (
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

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

func coreLaunch(program string) core.Launch {
	return core.Launch{Execution: "e", AgentName: "a", Kind: "claude", Descriptor: launch.CoreDescriptor{Harness: []string{program}}}
}

// A program that runs the tool in a container starts as it was, and the status says so.
func TestASessionInAContainerIsNotCounted(t *testing.T) {
	settings, _ := usageSettings(t)
	settings.SandboxPrograms = []string{"claude"}
	h, w, row := startOnCore(t, settings, true, nil)
	if got := w.Execed(row.LaunchIntent); !slices.Equal(got, []string{"/usr/local/bin/claude"}) {
		t.Errorf("%q", got)
	}
	if env := strings.Join(w.ExecEnv(row.LaunchIntent), "\n"); strings.Contains(env, "OTEL") || strings.Contains(env, "HERDSMAN_USAGE") {
		t.Errorf("%s", env)
	}
	if got := reasons(t, h.d); !slices.Equal(got, []string{"sessions in a container are not counted"}) {
		t.Errorf("%q", got)
	}
}

func TestAProgramAroundTheToolSaysWhy(t *testing.T) {
	u := newUsageHarness(t)
	if u.d.usageReporting(coreLaunch("/opt/box")) != nil || len(reasons(t, u.d)) != 0 {
		t.Error("nobody is signed in")
	}
	u.signIn("ada")
	if u.d.usageReporting(coreLaunch("/opt/box")) != nil {
		t.Error("it reports")
	}
	if got := reasons(t, u.d); len(got) != 1 || !strings.HasPrefix(got[0], "another program starts it") {
		t.Errorf("%q", got)
	}
}

// No text of the system or of another process gets into the status.
func TestTheReasonsAreFixed(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	for why, want := range map[string]string{
		"open /home/ada/private: \x1b[31mno": "its settings for reporting could not be made",
		attach.ErrOwnTelemetry.Error():       attach.ErrOwnTelemetry.Error(),
		core.Restricted:                      core.Restricted,
	} {
		l := coreLaunch("/opt/claude")
		l.AgentName = "a\x1b[1m\u202eb\n"
		u.d.notReported(l, why)
		got, err := usageRPC{u.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
		if err != nil {
			t.Fatal(err)
		}
		last := got.GetNotCounted()[len(got.GetNotCounted())-1]
		if last.GetReason() != want || last.GetAgent() != "a[1mb" {
			t.Errorf("%q %q", last.GetReason(), last.GetAgent())
		}
		u.d.usage.uncounted.forget("e")
	}
	off := false
	u.mu.Lock()
	u.settings = &configv1.Usage{Enabled: &off}
	u.mu.Unlock()
	u.d.checkUsage()
	u.d.notReported(coreLaunch("/opt/claude"), "x")
	if got := reasons(t, u.d); len(got) != 0 {
		t.Errorf("while it is off: %q", got)
	}
}
