package main

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/sdk/client"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// governedBy is a daemon that reads these values for every repository.
type governedBy struct {
	configv1.ConfigService
	values []*configv1.ShownValue
}

func (g governedBy) Show(context.Context, *configv1.ShowRequest) (*configv1.ShowResponse, error) {
	return &configv1.ShowResponse{Values: g.values}, nil
}

// resumes counts the resumes that reach the daemon.
type resumes struct {
	daemonv1.RouteService
	n int
}

func (r *resumes) Resume(context.Context, *daemonv1.RouteServiceResumeRequest) (*daemonv1.RouteServiceResumeResponse, error) {
	r.n++
	return &daemonv1.RouteServiceResumeResponse{}, nil
}

func TestAStartIsHeldToWhatItsCommandStates(t *testing.T) {
	configHome(t)
	repo := t.TempDir()
	strict := filepath.Join(t.TempDir(), "strict.toml")
	writeConfig(t, strict, "[policy]\nprofile = \"restricted\"\ndeny = [\"curl\"]\nroots = [\"/a\"]\n")
	loose := &client.Client{Config: governedBy{values: []*configv1.ShownValue{{Key: "policy.profile", Value: "trusted-local"}, {Key: "policy.roots", Value: `["/a","/b"]`}}}}
	held := &client.Client{Config: governedBy{values: []*configv1.ShownValue{{Key: "policy.profile", Value: "restricted"}, {Key: "policy.deny", Value: `["curl"]`}, {Key: "policy.roots", Value: `["/a"]`}}}}
	ctx := context.Background()
	for _, named := range []struct{ how, file, variable string }{{"-c", strict, ""}, {"HERDSMAN_CONFIG", "", strict}} {
		t.Setenv("HERDSMAN_CONFIG", named.variable)
		if err := admitStated(ctx, loose, repo, named.file); err == nil || !strings.Contains(err.Error(), "policy.profile, policy.deny, policy.roots") {
			t.Errorf("%s: %v", named.how, err)
		}
		if err := admitStated(ctx, held, repo, named.file); err != nil {
			t.Errorf("%s where the repository says the same: %v", named.how, err)
		}
	}
}

func TestResumeIsHeldToItsEnvironment(t *testing.T) {
	configHome(t)
	routes := &resumes{}
	sdk := &client.Client{Config: governedBy{}, Route: routes}
	resume := func() error {
		_, err := resumeVerb.call(context.Background(), sdk, &corev1.RouteId{Value: "harbor"}, t.TempDir(), true, controlFlags{})
		return err
	}
	t.Setenv("HERDSMAN_POLICY__PROFILE", "restricted")
	if err := resume(); err == nil || !strings.Contains(err.Error(), "policy.profile") || routes.n != 0 {
		t.Fatalf("%d resumes: %v", routes.n, err)
	}
	t.Setenv("HERDSMAN_POLICY__PROFILE", "trusted-local")
	if err := resume(); err != nil || routes.n != 1 {
		t.Fatalf("%d resumes: %v", routes.n, err)
	}
}

func TestUpRefusesAStricterFileBeforeAnythingStarts(t *testing.T) {
	w, _, repo := coreDaemon(t)
	w.OpenApp()
	strict := filepath.Join(filepath.Dir(repo), "strict.toml")
	writeConfig(t, strict, "[policy]\nprofile = \"restricted\"\n")
	args := []string{"up", "harbor", "-p", "x", "-o", "codex --no-daemon", "--no-adjutant", "--no-tui", "--backend", "herdr-core", "-c", strict}
	out, errText, code := call(t, args...)
	if live := w.Core.Live(); len(live) != 0 {
		t.Errorf("%d agents were started", len(live))
	}
	if code != 1 || out != "" || !strings.Contains(errText, strict) || !strings.Contains(errText, "policy.profile") {
		t.Fatalf("code %d\n%s\n%s", code, out, errText)
	}
}
