// Package toolfiles reads what a person has set in the files of Claude Code and
// Codex: whether telemetry already goes somewhere, and the status line. It never
// writes one.
package toolfiles

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
)

// Finder knows the folders that a machine's administrator writes to.
type Finder struct {
	ClaudeManaged string
	CodexManaged  string
}

// System has the folders of this system.
func System() Finder {
	f := Finder{ClaudeManaged: "/etc/claude-code", CodexManaged: "/etc/codex"}
	if runtime.GOOS == "darwin" {
		f.ClaudeManaged = "/Library/Application Support/ClaudeCode"
	}
	return f
}

// Find reads the files that a tool would, started in cwd with env.
func (f Finder) Find(service, cwd string, env []string) (attach.Found, error) {
	switch service {
	case "claude":
		return f.claude(cwd, env)
	case "codex":
		return f.codex(cwd, env)
	}
	return attach.Found{}, attach.ErrTool
}

func (f Finder) claude(cwd string, env []string) (attach.Found, error) {
	var found attach.Found
	own := cmpOr(value(env, "CLAUDE_CONFIG_DIR"), inHome(env, ".claude"))
	mine := filepath.Join(own, "settings.json")
	files := []string{mine, filepath.Join(f.ClaudeManaged, "managed-settings.json")}
	more, err := filepath.Glob(filepath.Join(f.ClaudeManaged, "managed-settings.d", "*.json"))
	if err != nil {
		return found, attach.ErrUnreadable
	}
	files = append(files, more...)
	for _, dir := range parents(cwd, value(env, "HOME")) {
		files = append(files, filepath.Join(dir, ".claude", "settings.json"), filepath.Join(dir, ".claude", "settings.local.json"))
	}
	slices.Sort(files)
	for _, file := range slices.Compact(files) {
		raw, err := read(file)
		if err != nil {
			return attach.Found{}, err
		}
		if raw == nil {
			continue
		}
		var s struct {
			Env        map[string]json.RawMessage `json:"env"`
			Helper     json.RawMessage            `json:"otelHeadersHelper"`
			StatusLine json.RawMessage            `json:"statusLine"`
		}
		if json.Unmarshal(raw, &s) != nil {
			return attach.Found{}, attach.ErrUnreadable
		}
		found.Telemetry = found.Telemetry || len(s.Helper) > 0
		for name := range s.Env {
			found.Telemetry = found.Telemetry || attach.TelemetryVariable(name)
		}
		switch {
		case len(s.StatusLine) == 0 || string(s.StatusLine) == "null":
		case file == mine:
			found.StatusLine = s.StatusLine
		default:
			// A command of a repository or an administrator stays where it is:
			// moved into an option of ours, it would have the trust of the person.
			found.KeepLine = true
		}
	}
	return found, nil
}

// otel finds a table or a key of that name in TOML. It can find one too many,
// in a text, and then the tool starts as it did before.
var otel = regexp.MustCompile(`(?m)^\s*(\[.*\botel\b|["']?otel["']?\s*[.=]|.*[{,.]\s*["']?otel["']?\s*[.=])`)

func (f Finder) codex(cwd string, env []string) (attach.Found, error) {
	home := cmpOr(value(env, "CODEX_HOME"), inHome(env, ".codex"))
	var files []string
	for _, dir := range []string{home, f.CodexManaged} {
		// A profile is a file of its own there.
		found, err := filepath.Glob(filepath.Join(dir, "*.toml"))
		if err != nil {
			return attach.Found{}, attach.ErrUnreadable
		}
		files = append(files, found...)
	}
	for _, dir := range parents(cwd, value(env, "HOME")) {
		files = append(files, filepath.Join(dir, ".codex", "config.toml"))
	}
	for _, file := range files {
		raw, err := read(file)
		if err != nil {
			return attach.Found{}, err
		}
		if otel.Match(raw) {
			return attach.Found{Telemetry: true}, nil
		}
	}
	return attach.Found{}, nil
}

// read returns nothing for a file that is not there.
func read(file string) ([]byte, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) || err != nil && isNotFolder(file) {
		return nil, nil
	}
	if err != nil {
		return nil, attach.ErrUnreadable
	}
	return raw, nil
}

// isNotFolder says whether a file cannot be there, because its folder is a file.
func isNotFolder(file string) bool {
	info, err := os.Stat(filepath.Dir(file))
	return err == nil && !info.IsDir()
}

// parents are the folders from dir upwards that can have a repository's settings.
// The ones in the home folder are the person's own.
func parents(dir, home string) (out []string) {
	for dir = filepath.Clean(dir); ; dir = filepath.Dir(dir) {
		if dir != filepath.Clean(home) {
			out = append(out, dir)
		}
		if filepath.Dir(dir) == dir {
			return out
		}
	}
}

func value(env []string, name string) string {
	for _, assignment := range slices.Backward(env) {
		if v, ok := strings.CutPrefix(assignment, name+"="); ok {
			return v
		}
	}
	return ""
}

func inHome(env []string, folder string) string { return filepath.Join(value(env, "HOME"), folder) }

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
