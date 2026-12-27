package attach_test

import (
	"encoding/json"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
)

const secret = "5ec2e7"

var target = attach.Target{URL: "http://127.0.0.1:4777", Secret: secret, File: "/private/s.json"}

func noFile(string) ([]byte, error) { return nil, os.ErrNotExist }

func start(args ...string) attach.Start { return attach.Start{Args: args, Env: []string{"A=b"}} }

type claudeSettings struct {
	Env        map[string]string
	Model      string
	StatusLine struct {
		Type, Command string
		Padding       int
	}
}

// settingsOf reads the settings of a start, which are in its file.
func settingsOf(t *testing.T, s attach.Start) (c claudeSettings) {
	t.Helper()
	at := slices.Index(s.Args, "--settings")
	if at < 0 || s.Args[at+1] != target.File || json.Unmarshal(s.Settings, &c) != nil {
		t.Fatalf("%q", s.Args)
	}
	return c
}

func TestTheSecretIsOnlyInTheEnvironment(t *testing.T) {
	for _, service := range []string{"claude", "codex"} {
		given := start("--model", "x", "--", "--settings", "-c")
		got, err := attach.Attach(service, given, attach.Found{}, target, noFile)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.Join(got.Args, " ")+string(got.Settings), secret) {
			t.Errorf("%s: %q", service, got.Args)
		}
		want := []string{"A=b", "OTEL_EXPORTER_OTLP_METRICS_HEADERS=x-herdsman-session=" + secret}
		if service == "claude" {
			want = append(want, "HERDSMAN_USAGE_SESSION="+secret)
		}
		if !slices.Equal(got.Env, want) {
			t.Errorf("%s: %q", service, got.Env)
		}
		if n := len(got.Args); n <= 5 || !slices.Equal(got.Args[n-5:], given.Args) {
			t.Errorf("%s: what was given changed: %q", service, got.Args)
		}
	}
}

func TestClaudeCombinesTheSettings(t *testing.T) {
	const theirs = `{"model":"opus","env":{"B":"c"},"statusLine":{"type":"command","command":"mine","padding":2}}`
	file := func(name string) ([]byte, error) {
		if name != "s.json" {
			return nil, os.ErrNotExist
		}
		return []byte(theirs), nil
	}
	for _, args := range [][]string{{"-p", "--settings", theirs, "hi"}, {"-p", "--settings=" + theirs, "hi"}, {"-p", "--settings", "s.json", "hi"}} {
		found := attach.Found{StatusLine: []byte(`{"type":"command","command":"other"}`)}
		got, err := attach.Attach("claude", start(args...), found, target, file)
		if err != nil {
			t.Fatal(err)
		}
		c := settingsOf(t, got)
		if strings.Contains(strings.Join(got.Args, " "), "opus") {
			t.Errorf("their settings are arguments: %q", got.Args)
		}
		if len(got.Args) != 4 || got.Args[0] != "-p" || got.Args[3] != "hi" {
			t.Errorf("%q", got.Args)
		}
		if c.Model != "opus" || c.Env["B"] != "c" || c.Env["OTEL_METRICS_EXPORTER"] != "otlp" || c.Env["OTEL_EXPORTER_OTLP_METRICS_ENDPOINT"] != target.URL+"/v1/metrics" {
			t.Errorf("%+v", c)
		}
		if c.StatusLine.Padding != 2 || !strings.Contains(c.StatusLine.Command, "'mine'") {
			t.Errorf("%+v", c.StatusLine)
		}
	}
}

func TestAStartThatStaysAsItIs(t *testing.T) {
	for name, c := range map[string]struct {
		service string
		start   attach.Start
		found   attach.Found
		want    error
	}{
		"their files":            {"claude", start(), attach.Found{Telemetry: true}, attach.ErrOwnTelemetry},
		"their environment":      {"codex", attach.Start{Env: []string{"OTEL_EXPORTER_OTLP_ENDPOINT=x"}}, attach.Found{}, attach.ErrOwnTelemetry},
		"switched off by them":   {"claude", attach.Start{Env: []string{"CLAUDE_CODE_ENABLE_TELEMETRY=0"}}, attach.Found{}, attach.ErrOwnTelemetry},
		"claude, their env":      {"claude", start("--settings", `{"env":{"OTEL_METRICS_EXPORTER":"x"}}`), attach.Found{}, attach.ErrOwnTelemetry},
		"claude, their headers":  {"claude", start("--settings", `{"otelHeadersHelper":"x"}`), attach.Found{}, attach.ErrOwnTelemetry},
		"claude, no file":        {"claude", start("--settings", "gone.json"), attach.Found{}, attach.ErrUnreadable},
		"claude, no value":       {"claude", start("--settings"), attach.Found{}, attach.ErrUnreadable},
		"claude, not JSON":       {"claude", start("--settings", "{x"), attach.Found{}, attach.ErrUnreadable},
		"claude, another env":    {"claude", start("--settings", `{"env":[]}`), attach.Found{}, attach.ErrUnreadable},
		"claude, another line":   {"claude", start(), attach.Found{StatusLine: []byte(`{"type":"new"}`)}, attach.ErrUnreadable},
		"codex, their exporter":  {"codex", start("-c", `otel.metrics_exporter="none"`), attach.Found{}, attach.ErrOwnTelemetry},
		"codex, not the last":    {"codex", start("--config", `otel.exporter="none"`, "-c", "model=x"), attach.Found{}, attach.ErrOwnTelemetry},
		"codex, joined":          {"codex", start(`--config=otel.exporter="none"`), attach.Found{}, attach.ErrOwnTelemetry},
		"codex, in the word":     {"codex", start(`-cotel.exporter="none"`), attach.Found{}, attach.ErrOwnTelemetry},
		"codex, quoted":          {"codex", start("-c", `"otel" . 'exporter'="none"`), attach.Found{}, attach.ErrOwnTelemetry},
		"codex, the whole table": {"codex", start("-c", `otel={environment="x"}`), attach.Found{}, attach.ErrUnreadable},
		"codex, a profile's":     {"codex", start("-c", `profiles.work.otel.exporter="none"`), attach.Found{}, attach.ErrOwnTelemetry},
		"codex, its table":       {"codex", start("-c", `profiles.work.otel={}`), attach.Found{}, attach.ErrUnreadable},
		"claude, restricted":     {"claude", start("--restricted"), attach.Found{}, attach.ErrMode},
		"claude, some sources":   {"claude", start("--setting-sources", "project"), attach.Found{}, attach.ErrMode},
		"claude, joined sources": {"claude", start("--setting-sources=project"), attach.Found{}, attach.ErrMode},
		"claude, bare":           {"claude", start("--bare"), attach.Found{}, attach.ErrMode},
		"claude, safe":           {"claude", start("--safe-mode"), attach.Found{}, attach.ErrMode},
		"another tool":           {"gemini", start(), attach.Found{}, attach.ErrTool},
	} {
		if got, err := attach.Attach(c.service, c.start, c.found, target, noFile); !errors.Is(err, c.want) || got.Args != nil || got.Env != nil || got.Settings != nil {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	if _, err := attach.Attach("codex", start("-c", `otel.environment="x"`, "-c", "model=x"), attach.Found{}, target, noFile); err != nil {
		t.Errorf("an option that does not say where telemetry goes: %v", err)
	}
}

// A program can see the first of two variables with one name.
func TestAnOldSessionIsNotKept(t *testing.T) {
	got, err := attach.Attach("claude", attach.Start{Env: []string{"HERDSMAN_USAGE_SESSION=old", "A=b"}}, attach.Found{}, target, noFile)
	if err != nil || slices.Contains(got.Env, "HERDSMAN_USAGE_SESSION=old") || !slices.Contains(got.Env, "HERDSMAN_USAGE_SESSION="+secret) {
		t.Errorf("%q, %v", got.Env, err)
	}
}
