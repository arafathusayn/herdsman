package toolfiles_test

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/toolfiles"
)

const line = `{"statusLine":{"type":"command","command":"mine"}}`

func TestFind(t *testing.T) {
	for name, c := range map[string]struct {
		service string
		files   map[string]string
		env     map[string]string
		want    attach.Found
		err     error
	}{
		"nothing, claude":        {service: "claude"},
		"nothing, codex":         {service: "codex"},
		"the person's line":      {service: "claude", files: map[string]string{"home/.claude/settings.json": line}, want: attach.Found{StatusLine: []byte(`{"type":"command","command":"mine"}`)}},
		"another config folder":  {service: "claude", files: map[string]string{"home/.claude/settings.json": `{"env":{"OTEL_X":"1"}}`, "other/settings.json": `{}`}, env: map[string]string{"CLAUDE_CONFIG_DIR": "other"}},
		"their telemetry":        {service: "claude", files: map[string]string{"home/.claude/settings.json": `{"env":{"CLAUDE_CODE_ENABLE_TELEMETRY":"1"}}`}, want: attach.Found{Telemetry: true}},
		"their headers":          {service: "claude", files: map[string]string{"home/.claude/settings.json": `{"otelHeadersHelper":"x"}`}, want: attach.Found{Telemetry: true}},
		"the administrator's":    {service: "claude", files: map[string]string{"etc/claude/managed-settings.d/a.json": `{"env":{"OTEL_X":"1"}}`}, want: attach.Found{Telemetry: true}},
		"a repository's line":    {service: "claude", files: map[string]string{"home/repo/.claude/settings.json": line}, want: attach.Found{KeepLine: true}},
		"an administrator's too": {service: "claude", files: map[string]string{"etc/claude/managed-settings.json": line}, want: attach.Found{KeepLine: true}},
		"a repository's metrics": {service: "claude", files: map[string]string{"home/repo/.claude/settings.local.json": `{"env":{"OTEL_X":"1"}}`}, want: attach.Found{Telemetry: true}},
		"not JSON":               {service: "claude", files: map[string]string{"home/.claude/settings.json": `{`}, err: attach.ErrUnreadable},
		"codex, a table":         {service: "codex", files: map[string]string{"home/.codex/config.toml": "model = \"x\"\n[otel]\nexporter = \"none\"\n"}, want: attach.Found{Telemetry: true}},
		"codex, a key":           {service: "codex", files: map[string]string{"home/.codex/config.toml": "otel.exporter = \"none\"\n"}, want: attach.Found{Telemetry: true}},
		"codex, inline":          {service: "codex", files: map[string]string{"home/.codex/config.toml": "profiles = { a = { otel = {} } }\n"}, want: attach.Found{Telemetry: true}},
		"codex, a profile":       {service: "codex", files: map[string]string{"home/.codex/work.toml": "[profiles.x.otel]\n"}, want: attach.Found{Telemetry: true}},
		"codex, a repository":    {service: "codex", files: map[string]string{"home/repo/.codex/config.toml": "[otel]\n"}, want: attach.Found{Telemetry: true}},
		"codex, administrator":   {service: "codex", files: map[string]string{"etc/codex/managed_config.toml": "[otel]\n"}, want: attach.Found{Telemetry: true}},
		"codex, another home":    {service: "codex", files: map[string]string{"home/.codex/config.toml": "[otel]\n"}, env: map[string]string{"CODEX_HOME": "other"}},
		"codex, nothing of it":   {service: "codex", files: map[string]string{"home/.codex/config.toml": "[hotels]\nmodel = \"x\" # otel\n"}},
		"another tool":           {service: "gemini", err: attach.ErrTool},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			cwd := filepath.Join(root, "home", "repo", "sub")
			if err := os.MkdirAll(cwd, 0o700); err != nil {
				t.Fatal(err)
			}
			for file, text := range c.files {
				path := filepath.Join(root, file)
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := []string{"HOME=" + filepath.Join(root, "home")}
			for _, key := range []string{"CLAUDE_CONFIG_DIR", "CODEX_HOME"} {
				if v, ok := maps.Clone(c.env)[key]; ok {
					env = append(env, key+"="+filepath.Join(root, v))
				}
			}
			f := toolfiles.Finder{ClaudeManaged: filepath.Join(root, "etc", "claude"), CodexManaged: filepath.Join(root, "etc", "codex")}
			got, err := f.Find(c.service, cwd, env)
			if !errors.Is(err, c.err) || got.Telemetry != c.want.Telemetry || got.KeepLine != c.want.KeepLine || string(got.StatusLine) != string(c.want.StatusLine) {
				t.Errorf("%+v, %v", got, err)
			}
		})
	}
}
