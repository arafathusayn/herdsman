package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/doctor"
	"github.com/arafathusayn/herdsman/sdk/config"
	corev1 "github.com/arafathusayn/herdsman/sdk/core/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

const reporting = "[usage]\nenabled = true\n[usage.orgs.acme]\nclient_id = \"c1\"\n"

// signInsOf writes the person's settings under HOME and answers as a daemon with
// these sign-ins. It counts the calls.
func signInsOf(t *testing.T, settings string, status func(context.Context) (*daemonv1.AuthServiceStatusResponse, error)) *int {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HERDSMAN_CONFIG", "")
	dir := config.UserDir(os.Environ())
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeConfig(t, filepath.Join(dir, "config.toml"), settings)
	calls := new(int)
	real := dialAuth
	t.Cleanup(func() { dialAuth = real })
	dialAuth = func() (daemonv1.AuthService, func(), error) {
		*calls++
		return statusOnly{status: status}, func() {}, nil
	}
	return calls
}

type statusOnly struct {
	daemonv1.AuthService
	status func(context.Context) (*daemonv1.AuthServiceStatusResponse, error)
}

func (s statusOnly) Status(ctx context.Context, _ *daemonv1.AuthServiceStatusRequest) (*daemonv1.AuthServiceStatusResponse, error) {
	return s.status(ctx)
}

func signedOutOfTwo(context.Context) (*daemonv1.AuthServiceStatusResponse, error) {
	return &daemonv1.AuthServiceStatusResponse{SignIns: []*daemonv1.AuthSignIn{
		{Org: "acme", State: "signed_out"}, {Org: "good", State: "signed_in"}, {Org: "old", State: "not_set_up"}, {Org: "other", State: "ended"},
	}}, nil
}

const (
	acmeLine  = "usage for acme is not recorded, because nobody is signed in; run: herdsman auth login --org acme"
	otherLine = "usage for other is not recorded, because the sign-in has ended; run: herdsman auth login --org other"
)

func TestMissingSignIns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, settings := range map[string]string{
		"nothing": "", "off": "[usage]\nenabled = false\n[usage.orgs.acme]\nclient_id = \"c1\"\n",
		"not switched on": "[usage.orgs.acme]\nclient_id = \"c1\"\n", "no organisation": "[usage]\nenabled = true\n", "broken": reporting + "[[",
	} {
		if calls := signInsOf(t, settings, signedOutOfTwo); len(missingSignIns()) != 0 || *calls != 0 {
			t.Errorf("%s: %d calls", name, *calls)
		}
	}
	calls := signInsOf(t, reporting, signedOutOfTwo)
	if got := strings.Join(missingSignIns(), "\n"); got != acmeLine+"\n"+otherLine || *calls != 1 {
		t.Errorf("%s", got)
	}
	signInsOf(t, reporting, func(context.Context) (*daemonv1.AuthServiceStatusResponse, error) { return nil, errors.New("broken") })
	if got := missingSignIns(); len(got) != 0 {
		t.Errorf("a daemon that fails: %v", got)
	}
	// One that never answers is left within the limit.
	signInsOf(t, reporting, func(ctx context.Context) (*daemonv1.AuthServiceStatusResponse, error) {
		until, ok := ctx.Deadline()
		if !ok || time.Until(until) > signInWait {
			return nil, errors.New("no limit") // It would wait for ever.
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	if got := missingSignIns(); len(got) != 0 {
		t.Errorf("a daemon without an answer: %v", got)
	}
}

func TestUpWarnsOfAMissingSignIn(t *testing.T) {
	f := &fakeRuntime{backend: "herdr-core", selection: &daemonv1.RuntimeSelection{Backend: "herdr-core", Source: "flag"}}
	routes := &upRoutes{}
	upDaemonWith(t, f, routes)
	up := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runUp(append([]string{"harbor", "--no-tui", "--no-adjutant", "-o", "codex --no-daemon", "-p", "ship it"}, args...), nil, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	calls := signInsOf(t, "", signedOutOfTwo)
	code, out, errs := up()
	if *calls != 0 || strings.Contains(errs, "usage for") || routes.ups != 1 {
		t.Fatalf("without [usage]: %d calls, %d starts, %q", *calls, routes.ups, errs)
	}
	calls = signInsOf(t, reporting, signedOutOfTwo)
	nowCode, nowOut, nowErrs := up()
	if want := "herdsman: warning: " + acmeLine + "\nherdsman: warning: " + otherLine + "\n" + errs; nowErrs != want || nowOut != out || nowCode != code || routes.ups != 2 || *calls != 1 {
		t.Errorf("%d calls, %d starts, %d, %q, %q", *calls, routes.ups, nowCode, nowOut, nowErrs)
	}
	if up("--dry-run"); *calls != 1 {
		t.Error("a dry run asks about sign-ins")
	}
}

func TestResumeWarnsOfAMissingSignInAndPauseDoesNot(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	folder := filepath.Join(t.TempDir(), "routes", "harbor")
	start := &daemonv1.RouteStart{Route: &corev1.RouteId{Value: "harbor"}, Folder: folder}
	answer := func(dry bool) *daemonv1.RouteControl {
		if dry {
			return &daemonv1.RouteControl{State: "planned", Control: "paused", Plan: "the plan\n"}
		}
		return &daemonv1.RouteControl{State: "done", Control: "changed"}
	}
	serveProcedures(t,
		rpc.Unary(daemonv1.RouteServiceName, "List", func(context.Context, *daemonv1.RouteServiceListRequest) (*daemonv1.RouteServiceListResponse, error) {
			return &daemonv1.RouteServiceListResponse{Starts: []*daemonv1.RouteStart{start}}, nil
		}),
		rpc.Unary(daemonv1.RouteServiceName, "Resume", func(_ context.Context, r *daemonv1.RouteServiceResumeRequest) (*daemonv1.RouteServiceResumeResponse, error) {
			return &daemonv1.RouteServiceResumeResponse{Result: answer(r.GetDryRun())}, nil
		}),
		rpc.Unary(daemonv1.RouteServiceName, "Pause", func(_ context.Context, r *daemonv1.RouteServicePauseRequest) (*daemonv1.RouteServicePauseResponse, error) {
			return &daemonv1.RouteServicePauseResponse{Result: answer(r.GetDryRun())}, nil
		}),
	)
	warning := "herdsman: warning: " + acmeLine + "\nherdsman: warning: " + otherLine + "\n"
	for _, c := range []struct {
		verb     controlVerb
		settings string
		args     []string
		want     string
		calls    int
	}{
		{resumeVerb, reporting, []string{"-y"}, warning, 1},
		{resumeVerb, "", []string{"-y"}, "", 0},
		{resumeVerb, reporting, []string{"--dry-run"}, "", 0},
		{pauseVerb, reporting, []string{"-y"}, "", 0},
	} {
		calls := signInsOf(t, c.settings, signedOutOfTwo)
		var out, errs bytes.Buffer
		code := runControl(c.verb, append([]string{folder}, c.args...), &out, &errs)
		if code != 0 || errs.String() != c.want || *calls != c.calls || strings.Contains(out.String(), "usage for") {
			t.Errorf("%s %v: %d, %d calls, %q, %q", c.verb.name, c.args, code, *calls, out.String(), errs.String())
		}
	}
}

func TestNewWarnsOfAMissingSignInOnlyForAnAgent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	real := dialTask
	t.Cleanup(func() { dialTask = real })
	dialTask = func() (daemonv1.TaskService, func(), error) { return newOnly{}, func() {}, nil }
	for _, c := range []struct {
		settings string
		args     []string
		warns    bool
	}{{reporting, []string{"--agent", "claude"}, true}, {reporting, nil, false}, {"", []string{"--agent", "claude"}, false}} {
		calls := signInsOf(t, c.settings, signedOutOfTwo)
		var out, errs bytes.Buffer
		code := runNew(append([]string{"probe", "--json"}, c.args...), nil, &out, &errs)
		if code != 0 || strings.Contains(errs.String(), acmeLine) != c.warns || (*calls > 0) != c.warns || strings.Contains(out.String(), "usage for") {
			t.Errorf("%v: %d, %d calls, %q, %q", c, code, *calls, out.String(), errs.String())
		}
	}
}

type newOnly struct{ daemonv1.TaskService }

func (newOnly) New(_ context.Context, r *daemonv1.TaskServiceNewRequest) (*daemonv1.TaskServiceNewResponse, error) {
	return &daemonv1.TaskServiceNewResponse{Task: r.GetTask()}, nil
}

func TestDoctorNamesAMissingSignIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	fakeDoctor(t, false)
	probes := doctorProbes
	calls := signInsOf(t, "", signedOutOfTwo)
	before, _, _ := call(t, "doctor")
	doctorProbes = func() (p doctor.Probes) {
		p = probes()
		p.SignIns = configuredDoctorProbes().SignIns
		return p
	}
	if off, _, _ := call(t, "doctor"); off != before || *calls != 0 {
		t.Errorf("without [usage]: %d calls\n%s", *calls, off)
	}
	signInsOf(t, reporting, signedOutOfTwo)
	out, errs, code := call(t, "doctor")
	if code != 0 || errs != "" || !strings.Contains(out, "\nwarn usage "+acmeLine+"\nwarn usage "+otherLine+"\n") {
		t.Errorf("%d, %q\n%s", code, errs, out)
	}
	if out, _, _ := call(t, "doctor", "--json"); !strings.Contains(out, `{"level":"warn","check":"usage","detail":"`+acmeLine+`"}`) {
		t.Errorf("%s", out)
	}
}

// A settings file that hangs does not hold a start either.
func TestMissingSignInsDoNotWaitForAFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pipe := filepath.Join(t.TempDir(), "config.toml")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skip(err)
	}
	t.Setenv("HERDSMAN_CONFIG", pipe)
	done := make(chan []string, 1)
	go func() { done <- missingSignIns() }()
	select {
	case got := <-done:
		if len(got) != 0 {
			t.Error(got)
		}
	case <-time.After(20 * signInWait):
		t.Error("it waits for the file")
	}
	if w, err := os.OpenFile(pipe, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
		_ = w.Close() // The reader that was left behind ends.
	}
}
