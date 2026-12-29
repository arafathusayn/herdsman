package automations

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/policy"
	sdkconfig "github.com/arafathusayn/herdsman/sdk/config"
)

func sourcedRig(t *testing.T, rule Rule, deny ...string) *rig {
	t.Helper()
	r := newRig(t)
	r.engine.Config, r.engine.Dir = Config{}, ""
	r.engine.Source = func(string) (Config, policy.Policy, error) {
		return Config{Enabled: true, Rules: []Rule{rule}}, policy.Policy{Deny: deny}, nil
	}
	return r
}

func TestASourcedRuleStartsInItsProject(t *testing.T) {
	project := t.TempDir()
	rule := Rule{Event: "route.started", Kind: KindShell, Body: "pwd > where"}
	r := sourcedRig(t, rule)
	if err := r.engine.Approvals.Approve(project, rule); err != nil {
		t.Fatal(err)
	}
	ev := Event{Key: "k", Kind: "route.started", Project: project}
	if got := one(t, r.engine.Fire(context.Background(), ev)); got.Status != StatusRan {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(project, "where")); err != nil {
		t.Fatal(err)
	}
}

// The log goes further than whoever asks with a dry run.
func TestOnlyADryRunNamesTheRuleOfThePolicy(t *testing.T) {
	rule := shellRule("task.done", "touch forbidden")
	r := newRig(t, rule)
	r.approve(t, rule)
	r.engine.Policy = policy.Policy{Deny: []string{"/HIDDEN/touch"}}
	if got := one(t, r.engine.Fire(context.Background(), event("task.done", "k1"))); got.Status != StatusDenied {
		t.Fatalf("%+v", got)
	}
	record, err := os.ReadFile(filepath.Join(r.engine.StateDir, "automations", "log.jsonl"))
	if err != nil || !strings.Contains(string(record), `"status":"denied"`) || !strings.Contains(string(record), "[policy] deny") || strings.Contains(string(record), "HIDDEN") {
		t.Errorf("%s %v", record, err)
	}
	dry := &Engine{Config: r.engine.Config, Approvals: r.engine.Approvals, Policy: r.engine.Policy, StateDir: r.engine.StateDir, Dir: r.dir, DryRun: true}
	if got := one(t, dry.Fire(context.Background(), event("task.done", "k2"))); got.Status != StatusDenied || !strings.Contains(got.Error, "HIDDEN") {
		t.Errorf("%+v", got)
	}
}

func TestASourcedPolicyDenies(t *testing.T) {
	project := t.TempDir()
	rule := Rule{Event: "route.started", Kind: KindShell, Body: "touch forbidden"}
	r := sourcedRig(t, rule, "touch")
	if err := r.engine.Approvals.Approve(project, rule); err != nil {
		t.Fatal(err)
	}
	ev := Event{Key: "k", Kind: "route.started", Project: project}
	if got := one(t, r.engine.Fire(context.Background(), ev)); got.Status != StatusDenied {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(project, "forbidden")); err == nil {
		t.Fatal("a denied command ran")
	}
}

func TestAnUnreadableSourceRunsNothingAndSaysSo(t *testing.T) {
	r := newRig(t)
	r.engine.Source = func(string) (Config, policy.Policy, error) {
		return Config{}, policy.Policy{}, errors.New("broken file")
	}
	got := one(t, r.engine.Fire(context.Background(), event("route.started", "k")))
	if got.Status != StatusError || !strings.Contains(got.Error, "broken file") {
		t.Fatalf("%+v", got)
	}
	data, err := os.ReadFile(filepath.Join(r.engine.StateDir, "automations", "log.jsonl"))
	if err != nil || !strings.Contains(string(data), "broken file") {
		t.Fatalf("%q %v", data, err)
	}
}

func TestLoadProjectReadsTheRepositorysSection(t *testing.T) {
	project := t.TempDir()
	text := "[schema]\nversion = \"1.0.0\"\n\n[policy]\ndeny = [\"rm\"]\n\n[automations]\nexperimental = true\n\n[automations.on.\"route.started\"]\nrun = \"echo hi\"\n"
	if err := os.WriteFile(filepath.Join(project, "herdsman.config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	config, pol, err := LoadProject(project, []string{"HOME=" + t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if !config.Enabled || len(config.Rules) != 1 || config.Rules[0].Body != "echo hi" {
		t.Fatalf("%+v", config)
	}
	if len(pol.Deny) != 1 || pol.Deny[0] != "rm" {
		t.Fatalf("%+v", pol)
	}
}

func TestLoadProjectRefusesABadSection(t *testing.T) {
	project := t.TempDir()
	text := "[schema]\nversion = \"1.0.0\"\n\n[automations.on.\"route.started\"]\nbuiltin = \"no such\"\n"
	if err := os.WriteFile(filepath.Join(project, "herdsman.config.toml"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadProject(project, []string{"HOME=" + t.TempDir()}); err == nil {
		t.Fatal("accepted")
	}
}

func TestLoadProjectRefusesABlankDeniedCommand(t *testing.T) {
	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "herdsman.config.toml"), []byte("[policy]\ndeny = [\" \"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, pol, err := LoadProject(project, []string{"HOME=" + t.TempDir()})
	if err == nil {
		t.Fatalf("accepted, and checking a command says: %v", pol.CheckCommand("echo hi"))
	}
}

func TestADryRunWithAnUnreadableSourceWritesNoLog(t *testing.T) {
	r := newRig(t)
	r.engine.DryRun = true
	r.engine.Source = func(string) (Config, policy.Policy, error) {
		return Config{}, policy.Policy{}, errors.New("broken file")
	}
	if got := one(t, r.engine.Fire(context.Background(), event("route.started", "k"))); got.Status != StatusError {
		t.Fatalf("%+v", got)
	}
	if _, err := os.Stat(filepath.Join(r.engine.StateDir, "automations", "log.jsonl")); err == nil {
		t.Fatal("a dry run wrote the log")
	}
}

func TestLoadProjectRefusesAnUnreadableFile(t *testing.T) {
	project := t.TempDir()
	for _, name := range []string{"herdsman.config.toml", "herdsman.config.json"} {
		if err := os.WriteFile(filepath.Join(project, name), []byte(""), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := LoadProject(project, []string{"HOME=" + t.TempDir()}); err == nil {
		t.Fatal("accepted")
	}
}

func TestApprovedAnswersForTheRulesCurrentChecksum(t *testing.T) {
	rule := Rule{Event: "e", Kind: KindShell, Body: "true"}
	r := newRig(t)
	if ok, err := r.engine.Approvals.Approved("proj", rule); ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
	r.approve(t, rule)
	if ok, err := r.engine.Approvals.Approved("proj", rule); !ok || err != nil {
		t.Fatalf("%v %v", ok, err)
	}
}

func TestLoadProjectReadsTheUsersOverrideForTheRepository(t *testing.T) {
	project := t.TempDir()
	environ := []string{"HOME=" + t.TempDir()}
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/app.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = project
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	user := sdkconfig.UserDir(environ)
	if err := os.MkdirAll(user, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(user, "config.toml"), []byte("[policy]\ndeny = [\"rm\"]\n[projects.\"github.com/acme/app\".policy]\ndeny = [\"curl\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, pol, err := LoadProject(project, environ)
	if err != nil || !slices.Equal(pol.Deny, []string{"rm", "curl"}) {
		t.Fatalf("%v %v", pol.Deny, err)
	}
}
