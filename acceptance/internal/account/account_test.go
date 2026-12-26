package account

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

const (
	noService  = "Could not find service"
	noUnit     = "LoadState=not-found\nUnitFileState=\nMainPID=0\n"
	launchdRun = "gui/501/ai.herdsman.daemon = {\n\tstate = running\n\tpid = 42\n}\n"
	systemdRun = "LoadState=loaded\nUnitFileState=enabled\nMainPID=42\n"
)

var hosted = map[string]string{"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "github-hosted"}

// fake is a fresh account whose service manager gives this one answer about
// the service. It counts what it was asked.
func fake(t *testing.T, goos string, env map[string]string, answer string) (Account, *int) {
	t.Helper()
	asked := new(int)
	return Account{GOOS: goos, Home: t.TempDir(), Getenv: func(k string) string { return env[k] },
		Query: func(name string, args ...string) (string, error) {
			*asked++
			if name == "launchctl" && args[len(args)-1] == domain() {
				return "", nil
			}
			if answer == noService {
				return answer, errors.New("exit status 113")
			}
			return answer, nil
		}}, asked
}

func TestOnlyAFreshHostedRunnerIsDisposable(t *testing.T) {
	for goos, nothing := range map[string]string{"darwin": noService, "linux": noUnit} {
		a, _ := fake(t, goos, hosted, nothing)
		if err := a.Disposable(); err != nil {
			t.Errorf("%s: a fresh runner: %v", goos, err)
		}
	}
}

func TestAPersonsMachineIsRefusedAndNothingIsAsked(t *testing.T) {
	for name, env := range map[string]map[string]string{
		"no runner":          {},
		"another CI":         {"RUNNER_ENVIRONMENT": "github-hosted"},
		"a self-hosted one":  {"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "self-hosted"},
		"an unknown one":     {"GITHUB_ACTIONS": "true"},
		"not quite the word": {"GITHUB_ACTIONS": "1", "RUNNER_ENVIRONMENT": "github-hosted"},
	} {
		for goos, nothing := range map[string]string{"darwin": noService, "linux": noUnit} {
			a, asked := fake(t, goos, env, nothing)
			if err := a.Disposable(); err == nil || !strings.Contains(err.Error(), "LACKS=disposable-account") {
				t.Errorf("%s on %s: %v", name, goos, err)
			}
			if *asked != 0 {
				t.Errorf("%s on %s: the service manager was asked %d times", name, goos, *asked)
			}
		}
	}
}

func TestAnAccountThatUsedHerdsmanIsRefused(t *testing.T) {
	for goos, nothing := range map[string]string{"darwin": noService, "linux": noUnit} {
		for name, path := range map[string]func(Account) string{
			"state": Account.PrivateHome, "lock": Account.LockFile, "service file": Account.UnitFile,
		} {
			a, _ := fake(t, goos, hosted, nothing)
			if err := os.MkdirAll(filepath.Dir(path(a)), 0o700); err != nil {
				t.Fatal(err)
			}
			// A link that leads nowhere counts as well.
			if err := os.Symlink("nowhere", path(a)); err != nil {
				t.Fatal(err)
			}
			if err := a.Disposable(); err == nil || !strings.Contains(err.Error(), path(a)) {
				t.Errorf("%s on %s: %v", name, goos, err)
			}
		}
	}
	for goos, runs := range map[string]string{"darwin": launchdRun, "linux": systemdRun} {
		a, _ := fake(t, goos, hosted, runs)
		if err := a.Disposable(); err == nil || !strings.Contains(err.Error(), "has a herdsman service") {
			t.Errorf("a service on %s: %v", goos, err)
		}
	}
}

func TestAServiceManagerThatDoesNotAnswerIsRefused(t *testing.T) {
	for _, goos := range []string{"darwin", "linux"} {
		a, _ := fake(t, goos, hosted, "")
		a.Query = func(string, ...string) (string, error) { return "", errors.New("no bus") }
		if err := a.Disposable(); err == nil || !strings.Contains(err.Error(), "no bus") {
			t.Errorf("%s: %v", goos, err)
		}
	}
	a, _ := fake(t, "linux", hosted, "")
	if err := a.Disposable(); err == nil {
		t.Error("an empty answer of systemctl passed")
	}
}

func TestServiceReadsTheProcess(t *testing.T) {
	for goos, runs := range map[string]string{"darwin": launchdRun, "linux": systemdRun} {
		a, _ := fake(t, goos, hosted, runs)
		if s, err := a.Service(); err != nil || s != (Service{Known: true, Enabled: true, PID: 42}) {
			t.Errorf("%s: %+v %v", goos, s, err)
		}
	}
	a, _ := fake(t, "darwin", hosted, launchdRun)
	ask := a.Query
	a.Query = func(name string, args ...string) (string, error) {
		if args[0] == "print-disabled" {
			return "\tdisabled services = {\n\t\t\"" + Label + "\" => disabled\n\t}\n", nil
		}
		return ask(name, args...)
	}
	if s, err := a.Service(); err != nil || s.Enabled {
		t.Errorf("a disabled LaunchAgent: %+v %v", s, err)
	}
}

func TestCurrentIgnoresHOME(t *testing.T) {
	scratch := t.TempDir()
	t.Setenv("HOME", scratch)
	a, err := Current(runtime.GOOS)
	if err != nil || a.Home == "" || a.Home == scratch {
		t.Fatalf("home %q, err %v", a.Home, err)
	}
}
