package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/doctor"
)

const (
	inactiveText = "[policy]\nmax_agents = 3\nprofile = \"trusted-local\"\n[policy.budget]\nwall = \"1h\"\n"
	activeText   = "[policy]\ndeny = [\"git push\"]\nprofile = \"trusted-local\"\nroots = [\"docs\"]\n"
)

// warnedOnce checks that stderr names path and both inactive keys on one line.
func warnedOnce(t *testing.T, stderr, path string) {
	t.Helper()
	want := "warning: " + path + " sets policy.budget.wall, policy.max_agents, which herdsman does not enforce yet\n"
	if strings.Count(stderr, want) != 1 || strings.Count(stderr, "does not enforce yet") != 1 {
		t.Errorf("want one %q in:\n%s", want, stderr)
	}
}

func TestConfigWarnsOfAPolicyKeyNothingEnforces(t *testing.T) {
	path := configHome(t)
	for _, args := range [][]string{
		{"show", "-c", path},
		{"show", "--strict", "-c", path},
		{"get", "-c", path},
		{"get", "--json", "-c", path},
		{"get", "policy.max_agents", "-c", path},
		{"get", "policy.max_agents", "--json", "--source", "-c", path},
		{"export", "--format", "json", "-c", path},
		{"set", "policy.max_agents", "3", "-c", path},
	} {
		writeConfig(t, path, inactiveText)
		code, out, errText := configCmd(t, args...)
		if code != 0 || strings.Contains(out, "enforce") {
			t.Errorf("%v: code %d, out %s", args, code, out)
		}
		warnedOnce(t, errText, path)
		writeConfig(t, path, activeText)
		if args[0] == "set" {
			args = []string{"set", "policy.profile", "restricted", "-c", path}
		} else if len(args) > 1 && args[1] == "policy.max_agents" {
			args[1] = "policy.profile"
		}
		if code, _, errText := configCmd(t, args...); code != 0 || errText != "" {
			t.Errorf("%v with active keys only: code %d, err %q", args, code, errText)
		}
	}
}

func TestConfigKeepsTheValueOfAnInactiveKey(t *testing.T) {
	path := configHome(t)
	writeConfig(t, path, inactiveText)
	if code, out, _ := configCmd(t, "get", "policy.budget.wall", "-c", path); code != 0 || strings.TrimSpace(out) != "1h" {
		t.Fatalf("code %d, out %q", code, out)
	}
}

// A value that could not work is part of the warning. It stops nothing.
func TestConfigWarnsOfABadValueOfAnInactiveKey(t *testing.T) {
	path := configHome(t)
	writeConfig(t, path, "[merge]\nclean = true\nverify = false\n[policy]\nlanding = \"foo\"\n")
	want := "warning: " + path + " sets merge.verify, policy.landing, which herdsman does not enforce yet; these values are not valid: policy.landing \"foo\" is not exact or delegated\n"
	for _, args := range [][]string{{"show", "--strict", "-c", path}, {"get", "policy.landing", "-c", path}} {
		if code, out, errText := configCmd(t, args...); code != 0 || !strings.Contains(out, "foo") || errText != want {
			t.Errorf("%v: code %d, out %s, err %q", args, code, out, errText)
		}
	}
}

func TestDoctorWarnsOfAPolicyKeyNothingEnforces(t *testing.T) {
	path := configHome(t)
	root := gitRepo(t, "https://github.com/acme/web.git")
	fakeDoctor(t, false)
	probes := doctorProbes
	doctorProbes = func() doctor.Probes {
		p := probes()
		p.Inactive = configuredDoctorProbes().Inactive
		return p
	}
	path = filepath.Join(root, filepath.Base(path))
	// The working folder is the resolved spelling of a temp folder.
	if dir, err := os.Getwd(); err == nil {
		path = filepath.Join(dir, filepath.Base(path))
	}
	writeConfig(t, path, inactiveText)
	out, errText, code := call(t, "doctor")
	if want := "warn inactive " + path + " sets policy.budget.wall, policy.max_agents, "; code != 0 || errText != "" || strings.Count(out, want) != 1 {
		t.Errorf("code %d, err %q, want one %q in:\n%s", code, errText, want, out)
	}
	out, _, code = call(t, "doctor", "--json")
	var report doctorReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 0 || !report.OK {
		t.Errorf("code %d, %v: %s", code, err, out)
	}
	writeConfig(t, path, activeText)
	if out, _, _ := call(t, "doctor"); strings.Contains(out, "inactive") {
		t.Errorf("active keys only:\n%s", out)
	}
}

func TestUpWarnsOnceOfAPolicyKeyNothingEnforces(t *testing.T) {
	_, _, repo := coreDaemon(t)
	path := filepath.Join(filepath.Dir(repo), "herdsman.config.toml")
	opened, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	up := func(args ...string) (int, string, string) {
		var stdout, stderr bytes.Buffer
		code := runUp(append([]string{"harbor", "--no-tui", "--no-adjutant", "-o", "codex --no-daemon", "-p", "ship it", "--dry-run"}, args...), nil, &stdout, &stderr)
		return code, stdout.String(), stderr.String()
	}
	writeConfig(t, path, string(opened)+activeText)
	if code, out, errText := up(); code != 0 || strings.Contains(errText, "enforce") {
		t.Fatalf("active keys only: code %d\n%s%s", code, out, errText)
	}
	writeConfig(t, path, string(opened)+inactiveText)
	for _, args := range [][]string{nil, {"-c", path}} {
		code, out, errText := up(args...)
		if code != 0 || strings.Contains(out, "enforce") {
			t.Errorf("%v: code %d\n%s", args, code, out)
		}
		warnedOnce(t, errText, path)
	}
	writeConfig(t, path, string(opened))
	named := filepath.Join(filepath.Dir(repo), "other.toml")
	writeConfig(t, named, string(opened)+inactiveText)
	_, _, errText := up("-c", named)
	warnedOnce(t, errText, named)
}
