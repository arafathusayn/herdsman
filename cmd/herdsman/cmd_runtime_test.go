package main

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// fakeRuntime answers the runtime verbs as a daemon would.
type fakeRuntime struct {
	backend, source string
	doctor          *daemonv1.RuntimeServiceDoctorRequest
	list            *daemonv1.RuntimeServiceListExecutionsRequest
	submit          *daemonv1.RuntimeServiceSubmitRequest
	show            *daemonv1.RuntimeServiceShowRequest
	read            []string
	selection       *daemonv1.RuntimeSelection // Nil means the installation default.
	problems        []string
	unchosen        string // The doctor's line on an installation default that nobody chose.
}

func (f *fakeRuntime) ListExecutions(_ context.Context, req *daemonv1.RuntimeServiceListExecutionsRequest) (*daemonv1.RuntimeServiceListExecutionsResponse, error) {
	f.list = req
	return &daemonv1.RuntimeServiceListExecutionsResponse{Executions: []*daemonv1.Execution{
		{Ref: &corev1.RuntimeRef{Backend: "herdr-tui", ExecutionId: "11111111-1111-4111-8111-111111111111", Generation: 1, Pane: "w1:p2"},
			Route: &corev1.RouteId{Value: "harbor"}, Agent: "proj-harbor-orchestrator", Role: "orchestrator", Source: "record",
			Observation: &daemonv1.ExecutionObservation{Process: "live", Readiness: "ready", Program: "idle"}},
		{Ref: &corev1.RuntimeRef{Backend: "herdr-tui"}, Route: &corev1.RouteId{Value: "old"}, Agent: "proj-old-orchestrator", Source: "legacy"},
	}}, nil
}

func (f *fakeRuntime) GetExecution(context.Context, *daemonv1.RuntimeServiceGetExecutionRequest) (*daemonv1.RuntimeServiceGetExecutionResponse, error) {
	return nil, rpc.Errorf(rpc.NotFound, "no execution")
}

func (f *fakeRuntime) Doctor(_ context.Context, req *daemonv1.RuntimeServiceDoctorRequest) (*daemonv1.RuntimeServiceDoctorResponse, error) {
	f.doctor = req
	state := "ok"
	if f.backend == "herdr-core" {
		state = "fail"
	}
	selection := f.selection
	if selection == nil {
		selection = &daemonv1.RuntimeSelection{Backend: f.backend, Source: "installation"}
	}
	checks := []*daemonv1.RuntimeCheck{{Name: "backend", State: state, Detail: f.backend}}
	if f.unchosen != "" {
		checks = append(checks, &daemonv1.RuntimeCheck{Name: "installation-default", State: "warn", Detail: f.unchosen})
	}
	return &daemonv1.RuntimeServiceDoctorResponse{
		Selection:    selection,
		Installation: &daemonv1.RuntimeServiceGetDefaultResponse{Backend: f.backend, Source: f.source},
		Backends: []*daemonv1.BackendReport{
			{Backend: "herdr-core", Reason: `herdr-core is not available in this build; set backend = "herdr-tui"`},
			{Backend: "herdr-tui", Available: true},
		},
		Checks: checks,
	}, nil
}

func (f *fakeRuntime) GetDefault(context.Context, *daemonv1.RuntimeServiceGetDefaultRequest) (*daemonv1.RuntimeServiceGetDefaultResponse, error) {
	return &daemonv1.RuntimeServiceGetDefaultResponse{Backend: f.backend, Source: f.source, WrittenAt: 1_800_000_000_000}, nil
}

func (f *fakeRuntime) SetDefault(_ context.Context, req *daemonv1.RuntimeServiceSetDefaultRequest) (*daemonv1.RuntimeServiceSetDefaultResponse, error) {
	if req.GetBackend() != "herdr-core" && req.GetBackend() != "herdr-tui" {
		return nil, rpc.Errorf(rpc.InvalidArgument, "%q is not a backend", req.GetBackend())
	}
	prev := f.backend
	f.backend, f.source = req.GetBackend(), "set"
	return &daemonv1.RuntimeServiceSetDefaultResponse{Backend: f.backend, Previous: prev}, nil
}

func (f *fakeRuntime) Show(_ context.Context, req *daemonv1.RuntimeServiceShowRequest) (*daemonv1.RuntimeServiceShowResponse, error) {
	f.show = req
	if req.GetExecutionId() != "11111111-1111-4111-8111-111111111111" {
		return nil, rpc.Errorf(rpc.NotFound, "no execution %s", req.GetExecutionId())
	}
	return &daemonv1.RuntimeServiceShowResponse{Backend: "herdr-core", Problems: f.problems}, nil
}

// runtime show reaches the daemon's Show with the id it is given and creates
// nothing itself.
func TestRuntimeShowFocusesThroughTheDaemon(t *testing.T) {
	f := &fakeRuntime{backend: "herdr-core", source: "set"}
	withFakeRuntime(t, f)
	code, stdout, _ := runRuntimeArgs("show", "11111111-1111-4111-8111-111111111111")
	if code != 0 || !strings.Contains(stdout, "shown on herdr-core") || f.show.GetExecutionId() != "11111111-1111-4111-8111-111111111111" {
		t.Fatalf("%d %q %+v", code, stdout, f.show)
	}
	if code, _, stderr := runRuntimeArgs("show", "nope"); code != 1 || !strings.Contains(stderr, "no execution") {
		t.Fatalf("%d %q", code, stderr)
	}
	if code, _, _ := runRuntimeArgs("show"); code != 2 {
		t.Fatalf("no id: %d", code)
	}
}

// The native app was shown, so an optional view that is not there is a warning.
func TestRuntimeShowWarnsOfWhatWasNotShown(t *testing.T) {
	withFakeRuntime(t, &fakeRuntime{backend: "herdr-core", problems: []string{"optional TUI view: no socket"}})
	code, stdout, stderr := runRuntimeArgs("show", "11111111-1111-4111-8111-111111111111")
	if code != 0 || stdout != "shown on herdr-core\n" || stderr != "warning: optional TUI view: no socket\n" {
		t.Fatalf("%d %q %q", code, stdout, stderr)
	}
	if code, stdout, _ := runRuntimeArgs("show", "--json", "11111111-1111-4111-8111-111111111111"); code != 0 || !strings.Contains(stdout, `"optional TUI view: no socket"`) {
		t.Fatalf("%d %q", code, stdout)
	}
}

// The backend's source is the file, with its table for one repository.
func TestRuntimeDoctorNamesTheTableOfTheBackend(t *testing.T) {
	const table = `[projects."github.com/acme/app"]`
	selection := &daemonv1.RuntimeSelection{Backend: "herdr-tui", Source: "config", ConfigPath: "/u/config.toml", ConfigSection: table}
	withFakeRuntime(t, &fakeRuntime{backend: "herdr-tui", selection: selection})
	if code, stdout, _ := runRuntimeArgs("doctor"); code != 0 || !strings.Contains(stdout, "backend: herdr-tui (from config /u/config.toml "+table+")\n") {
		t.Fatalf("%d %q", code, stdout)
	}
	if _, note := backendFromDoctor(&daemonv1.RuntimeServiceDoctorResponse{Selection: selection}); note != "from config /u/config.toml "+table {
		t.Fatalf("the form's note: %q", note)
	}
}

func withFakeRuntime(t *testing.T, f *fakeRuntime) {
	t.Helper()
	oldDial, oldRepo := dialRuntime, runtimeRepo
	dialRuntime = func() (daemonv1.RuntimeService, func(), error) { return f, func() {}, nil }
	runtimeRepo = func() string { return "/srv/repo" }
	t.Cleanup(func() { dialRuntime, runtimeRepo = oldDial, oldRepo })
}

func runRuntimeArgs(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := runRuntime(args, nil, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

func TestRuntimeDefaultPrintsAndSets(t *testing.T) {
	f := &fakeRuntime{backend: "herdr-tui", source: "existing-store"}
	withFakeRuntime(t, f)
	code, out, _ := runRuntimeArgs("default")
	if code != 0 || !strings.HasPrefix(out, "herdr-tui (kept by the upgrade of an existing installation") {
		t.Fatalf("%d %q", code, out)
	}
	code, out, errOut := runRuntimeArgs("default", "herdr-core")
	if code != 0 || !strings.Contains(out, "herdr-core (was herdr-tui)") || !strings.Contains(errOut, "not available in this build") {
		t.Fatalf("%d %q %q", code, out, errOut)
	}
	if code, _, _ := runRuntimeArgs("default", "tui"); code != 1 {
		t.Fatalf("an unknown backend: exit %d", code)
	}
	if code, _, _ := runRuntimeArgs("default", "a", "b"); code != 2 {
		t.Fatalf("two values: exit %d", code)
	}
	code, out, _ = runRuntimeArgs("default", "--json")
	var got map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || got["backend"] != "herdr-core" || got["source"] != "set" {
		t.Fatalf("%d %q", code, out)
	}
}

func TestRuntimeDefaultJSONSaysThatTheBackendCannotRun(t *testing.T) {
	const reason = `herdr-core is not available in this build; set backend = "herdr-tui"`
	for backend, want := range map[string][]string{"herdr-core": {reason}, "herdr-tui": {}} {
		withFakeRuntime(t, &fakeRuntime{backend: "herdr-tui", source: "existing-store"})
		code, out, errOut := runRuntimeArgs("default", backend, "--json")
		var got struct {
			Backend  string   `json:"backend"`
			Previous string   `json:"previous"`
			Warnings []string `json:"warnings"`
		}
		if err := json.Unmarshal([]byte(out), &got); err != nil || code != 0 || got.Backend != backend || got.Previous != "herdr-tui" || got.Warnings == nil || !slices.Equal(got.Warnings, want) {
			t.Errorf("%s: %d %q %v", backend, code, out, err)
		}
		if strings.Count(errOut, reason) != len(want) {
			t.Errorf("%s: stderr %q", backend, errOut)
		}
	}
}

func TestRuntimeDoctorExitsOnAFailedCheck(t *testing.T) {
	f := &fakeRuntime{backend: "herdr-core", source: "new-store"}
	withFakeRuntime(t, f)
	code, out, _ := runRuntimeArgs("doctor", "--backend", "herdr-tui", "--route", "harbor")
	if code != 1 || !strings.Contains(out, "backend: herdr-core (from installation)") || !strings.Contains(out, `set backend = "herdr-tui"`) {
		t.Fatalf("%d %q", code, out)
	}
	if f.doctor.GetBackend() != "herdr-tui" || f.doctor.GetRoute().GetValue() != "harbor" || f.doctor.GetRepo() != "/srv/repo" {
		t.Fatalf("%+v", f.doctor)
	}
	f.backend = "herdr-tui"
	if code, _, _ := runRuntimeArgs("doctor", "--json"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if code, _, _ := runRuntimeArgs("doctor", "extra"); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

func TestRuntimeLsListsRecordsAndLegacyAgents(t *testing.T) {
	f := &fakeRuntime{backend: "herdr-tui"}
	withFakeRuntime(t, f)
	code, out, _ := runRuntimeArgs("ls", "--route", "harbor")
	if code != 0 || !strings.Contains(out, "11111111-1111-4111-8111-111111111111 (gen 1)") || !strings.Contains(out, "legacy") {
		t.Fatalf("%d %q", code, out)
	}
	if f.list.GetRoute().GetValue() != "harbor" || f.list.GetRepo() != "/srv/repo" {
		t.Fatalf("%+v", f.list)
	}
	if code, _, _ := runRuntimeArgs("nothing"); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

func TestUpSendsTheBackendFlag(t *testing.T) {
	var stderr bytes.Buffer
	f, ok := parseUp([]string{"harbor", "-p", "ship", "-a", "claude", "-o", "codex", "--backend", "herdr-tui"}, &stderr)
	if !ok || f.backend != "herdr-tui" {
		t.Fatalf("%+v %s", f, stderr.String())
	}
}
