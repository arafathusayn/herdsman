package attach_test

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
)

func inContainer(program string) attach.Target {
	return attach.Target{URL: "http://host.docker.internal:4777", Container: program}
}

type guestSettings struct {
	claudeSettings
	OtelHeadersHelper string
}

func guest(t *testing.T, args []string) (s guestSettings) {
	t.Helper()
	at := slices.Index(args, "--settings")
	if at < 0 || json.Unmarshal([]byte(args[at+1]), &s) != nil {
		t.Fatalf("%q", args)
	}
	return s
}

func TestAToolInAContainerGetsItsSettingsInAnArgument(t *testing.T) {
	const theirs = `{"model":"opus"}`
	for name, c := range map[string]struct {
		program string
		args    []string
		want    []string // S stands for the settings
	}{
		"a wrapper":         {"claude-box", []string{"--model", "x"}, []string{"--settings", "S", "--model", "x"}},
		"sbx":               {"sbx", []string{"run", "claude", "."}, []string{"run", "--env", "HERDSMAN_USAGE_SESSION", "claude", ".", "--", "--settings", "S"}},
		"sbx with options":  {"sbx", []string{"run", "claude", "--", "--model", "x"}, []string{"run", "--env", "HERDSMAN_USAGE_SESSION", "claude", "--", "--settings", "S", "--model", "x"}},
		"sbx with settings": {"sbx", []string{"run", "claude", "--", "--settings", theirs, "x"}, []string{"run", "--env", "HERDSMAN_USAGE_SESSION", "claude", "--", "--settings", "S", "x"}},
	} {
		got, err := attach.Attach("claude", start(c.args...), attach.Found{}, inContainer(c.program), noFile)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		s := guest(t, got.Args)
		shown := slices.Clone(got.Args)
		shown[slices.Index(shown, "--settings")+1] = "S"
		if !slices.Equal(shown, c.want) {
			t.Errorf("%s: %q", name, shown)
		}
		if s.Env["OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"] != "http://host.docker.internal:4777/v1/metrics" || !strings.Contains(s.StatusLine.Command, "http://host.docker.internal:4777/line") {
			t.Errorf("%s: %+v", name, s)
		}
		if name == "sbx with settings" && s.Model != "opus" {
			t.Errorf("%s: %+v", name, s)
		}
		// The program can send telemetry of its own, so it gets no OTEL variable.
		env := attach.WithContainerSecret(got.Env, secret)
		if !slices.Equal(env, []string{"A=b", "HERDSMAN_USAGE_SESSION=" + secret}) || strings.Contains(strings.Join(got.Args, " "), secret) {
			t.Errorf("%s: %q", name, env)
		}
	}
}

func TestAToolInAContainerThatCannotReport(t *testing.T) {
	for name, c := range map[string]struct {
		service, program string
		args             []string
		found            attach.Found
		want             error
	}{
		"codex":                  {"codex", "sbx", []string{"run", "codex"}, attach.Found{}, attach.ErrContainer},
		"a file of the person":   {"claude", "claude-box", []string{"--settings", "mine.json"}, attach.Found{}, attach.ErrUnreadable},
		"whose options are they": {"claude", "claude-box", []string{"--", "x"}, attach.Found{}, attach.ErrMode},
		"another command":        {"claude", "sbx", []string{"exec", "x"}, attach.Found{}, attach.ErrMode},
		"in the cloud":           {"claude", "sbx", []string{"run", "--cloud", "claude"}, attach.Found{}, attach.ErrMode},
		"their telemetry":        {"claude", "sbx", []string{"run", "claude"}, attach.Found{Telemetry: true}, attach.ErrOwnTelemetry},
	} {
		if got, err := attach.Attach(c.service, start(c.args...), c.found, inContainer(c.program), os.ReadFile); !errors.Is(err, c.want) {
			t.Errorf("%s: %q, %v", name, got.Args, err)
		}
	}
}

func TestTheHeadersHelperOfAContainer(t *testing.T) {
	got, err := attach.Attach("claude", start(), attach.Found{}, inContainer("claude-box"), noFile)
	if err != nil {
		t.Fatal(err)
	}
	out, _, _ := line(t, guest(t, got.Args).OtelHeadersHelper, "", "HERDSMAN_USAGE_SESSION="+secret)
	var headers map[string]string
	if json.Unmarshal([]byte(out), &headers) != nil || len(headers) != 1 || headers["X-Herdsman-Session"] != secret {
		t.Errorf("%q", out)
	}
}

// The person's own line is in the container, where only the script can find it.
func TestTheStatusLineOfAContainer(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not here")
	}
	got, err := attach.Attach("claude", start(), attach.Found{}, inContainer("claude-box"), noFile)
	if err != nil {
		t.Fatal(err)
	}
	command, home := guest(t, got.Args).StatusLine.Command, t.TempDir()
	path := "PATH=" + os.Getenv("PATH")
	if out, errs, code := line(t, command, "{}", path, "HOME="+home); out != "" || errs != "" || code != 0 {
		t.Errorf("without a line: %q %q %d", out, errs, code)
	}
	const theirs = `printf '\033[1m%s\n\n' "it's $(cat)"; exit 7`
	raw, _ := json.Marshal(map[string]any{"statusLine": map[string]string{"type": "command", "command": theirs}})
	if err := errors.Join(os.Mkdir(filepath.Join(home, ".claude"), 0o700), os.WriteFile(filepath.Join(home, ".claude", "settings.json"), raw, 0o600)); err != nil {
		t.Fatal(err)
	}
	for _, env := range [][]string{{path, "HOME=" + home}, {path, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude")}} {
		o1, _, c1 := line(t, theirs, "{\"a\":1}\n", env...)
		if o2, _, c2 := line(t, command, "{\"a\":1}\n", env...); o1 != o2 || c1 != c2 {
			t.Errorf("%q %d became %q %d", o1, c1, o2, c2)
		}
	}
}
