package daemon

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/gitrun"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

func TestUpRefusesAFileStricterThanTheRepository(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	ctx := context.Background()
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	q := upRequest(repo)
	q.DryRun = false
	q.Caller = &daemonv1.UpCaller{Pid: int64(os.Getpid())}
	for _, stated := range []struct {
		policy, key string
		code        rpc.Code
	}{
		{"profile = \"restricted\"", "policy.profile", rpc.FailedPrecondition},
		{"deny = [\"curl\"]", "policy.deny", rpc.FailedPrecondition},
		{"profile = \"restrictd\"", "policy.profile", rpc.InvalidArgument},
		{"deny = [\"\"]", "policy.deny", rpc.InvalidArgument},
	} {
		q.ConfigPath = writeLaunchConfig(t, h.dir, "[policy]\n"+stated.policy+"\n")
		for _, goesOn := range []bool{false, true} {
			q.Continue = goesOn
			_, err := c.Route.Up(ctx, q)
			if codeOf(err) != stated.code || !strings.Contains(err.Error(), stated.key) || !strings.Contains(err.Error(), q.ConfigPath) {
				t.Errorf("%s, continue %v: %v", stated.policy, goesOn, err)
			}
		}
	}
	list, err := c.Route.List(ctx, &daemonv1.RouteServiceListRequest{})
	if err != nil || len(list.GetStarts()) != 0 {
		t.Fatalf("a refused start was journaled: %v %v", list, err)
	}
}

func TestUpFindsARelativeFileInTheRepository(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo := filepath.Join(h.ph, "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(repo, "strict.toml"), "[policy]\nprofile = \"restricted\"\n")
	q := upRequest(repo)
	q.ConfigPath = "strict.toml"
	if _, err := c.Route.Up(context.Background(), q); codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "policy.profile") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpAcceptsAFileThatAsksForNoMore(t *testing.T) {
	h := newHarness(t)
	c := routeClient(t, h)
	repo := filepath.Join(h.ph, "proj")
	q := upRequest(repo)
	for _, text := range []string{
		"[policy]\nprofile = \"trusted-local\"\n",
		"[policy]\nlanding = \"exact\"\nmax_agents = 1\n",
	} {
		q.ConfigPath = writeLaunchConfig(t, h.dir, text)
		if _, err := c.Route.Up(context.Background(), q); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	// The repository's own restricted profile holds, whatever the file says.
	writeRestrictedConfig(t, repo)
	q.AdjutantCommand, q.PairManual = "codex", true
	for _, text := range []string{"[policy]\nprofile = \"restricted\"\n", "[policy]\nprofile = \"trusted-local\"\n"} {
		q.ConfigPath = writeLaunchConfig(t, h.dir, text)
		res, err := c.Route.Up(context.Background(), q)
		if err != nil || !strings.Contains(res.GetStart().GetPlan(), "restricted") {
			t.Errorf("%q in a restricted repository: %v\n%s", text, err, res.GetStart().GetPlan())
		}
	}
}

func TestTasksRefuseACallerStricterThanTheRepository(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	repo := filepath.Join(t.TempDir(), "proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	strict := filepath.Join(home, "strict.toml")
	mustWrite(t, strict, "[policy]\nprofile = \"restricted\"\n")
	service := &WorktreeService{ConfigDir: filepath.Join(home, "user")}
	r := &repository{git: &gitrun.Runner{}, main: repo, common: filepath.Join(repo, ".git")}
	for entry, want := range map[string]string{
		"HERDSMAN_POLICY__PROFILE=restricted":    "stricter policy.profile",
		"HERDSMAN_CONFIG=" + strict:              "stricter policy.profile",
		"HERDSMAN_POLICY__PROFILE=restrictd":     `"restrictd"`,
		"HERDSMAN_POLICY__PROFILE=trusted-local": "",
		"HERDSMAN_POLICY__LANDING=exact":         "",
	} {
		_, err := service.forCaller([]string{"HOME=" + home, entry}).shapeOf(r)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %v", entry, err)
		}
	}
	// A caller cannot loosen a restricted repository, and may agree with it.
	mustWrite(t, filepath.Join(repo, "herdsman.config.toml"), "[policy]\nprofile = \"restricted\"\n")
	for _, entry := range []string{"HERDSMAN_POLICY__PROFILE=trusted-local", "HERDSMAN_CONFIG=" + strict} {
		if shape, err := service.forCaller([]string{"HOME=" + home, entry}).shapeOf(r); err != nil || !shape.ownClone {
			t.Errorf("%s in a restricted repository: %+v %v", entry, shape, err)
		}
	}
}
