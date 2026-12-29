// Package toolfiles reads what a person has set in the files of Claude Code, Codex
// and Antigravity: whether telemetry already goes somewhere, and the status line. It never
// writes one of those.
package toolfiles

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/arafathusayn/herdsman/internal/usage/attach"
)

// Finder knows the folders that a machine's administrator writes to.
type Finder struct {
	ClaudeManaged string
	CodexManaged  string
	// AntigravityManaged can be empty, when there is none.
	AntigravityManaged string
}

// System has the folders of this system.
func System() Finder {
	f := Finder{ClaudeManaged: "/etc/claude-code", CodexManaged: "/etc/codex", AntigravityManaged: "/etc/antigravity"}
	if runtime.GOOS == "darwin" {
		f.ClaudeManaged = "/Library/Application Support/ClaudeCode"
		f.AntigravityManaged = "/Library/Application Support/Antigravity"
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
	case "antigravity":
		return f.antigravity(cwd, env)
	}
	return attach.Found{}, attach.ErrTool
}

func (f Finder) claude(cwd string, env []string) (attach.Found, error) {
	var found attach.Found
	cwd = realPath(cwd)
	own := realPath(cmpOr(value(env, "CLAUDE_CONFIG_DIR"), inHome(env, ".claude")))
	mine := filepath.Join(own, "settings.json")
	files := []string{mine, filepath.Join(f.ClaudeManaged, "managed-settings.json")}
	more, err := filesIn(filepath.Join(f.ClaudeManaged, "managed-settings.d"), ".json")
	if err != nil {
		return found, err
	}
	files = append(files, more...)
	for _, dir := range parents(cwd, value(env, "HOME")) {
		files = append(files, filepath.Join(dir, ".claude", "settings.json"), filepath.Join(dir, ".claude", "settings.local.json"))
	}
	slices.Sort(files)
	for _, file := range slices.Compact(files) {
		raw, err := ReadIfThere(file)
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
		found.Telemetry = found.Telemetry || len(s.Helper) > 0 && string(s.Helper) != "null"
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

// antigravity looks for a status line. The tool has no telemetry of its own.
func (f Finder) antigravity(cwd string, env []string) (attach.Found, error) {
	var found attach.Found
	mine := filepath.Join(inHome(env, ".gemini"), "antigravity-cli", "settings.json")
	files := []string{mine}
	if f.AntigravityManaged != "" {
		files = append(files, filepath.Join(f.AntigravityManaged, "admin_settings.json"))
	}
	for _, dir := range parents(cwd, value(env, "HOME")) {
		files = append(files, filepath.Join(dir, ".gemini", "settings.json"), filepath.Join(dir, ".agents", "settings.json"))
	}
	for _, file := range files {
		raw, err := ReadIfThere(file)
		if err != nil {
			return attach.Found{}, err
		}
		if raw == nil {
			continue
		}
		var s struct {
			StatusLine json.RawMessage `json:"statusLine"`
		}
		if json.Unmarshal(raw, &s) != nil {
			return attach.Found{}, attach.ErrUnreadable
		}
		switch {
		case len(s.StatusLine) == 0 || string(s.StatusLine) == "null":
		case file == mine:
			found.StatusLine = s.StatusLine
		default:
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
		found, err := filesIn(dir, ".toml")
		if err != nil {
			return attach.Found{}, err
		}
		files = append(files, found...)
	}
	for _, dir := range parents(cwd, value(env, "HOME")) {
		files = append(files, filepath.Join(dir, ".codex", "config.toml"))
	}
	for _, file := range files {
		raw, err := ReadIfThere(file)
		if err != nil {
			return attach.Found{}, err
		}
		if otel.Match(raw) {
			return attach.Found{Telemetry: true}, nil
		}
	}
	return attach.Found{}, nil
}

// filesIn lists the files of a folder with an ending, in any case, because a Mac
// opens config.TOML as config.toml. No folder has none.
func filesIn(dir, ending string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, attach.ErrUnreadable
	}
	var files []string
	for _, e := range entries {
		if strings.EqualFold(filepath.Ext(e.Name()), ending) {
			files = append(files, filepath.Join(dir, e.Name()))
		}
	}
	return files, nil
}

// maxFile is more than any settings file has.
const maxFile = 8 << 20

// Read reads a settings file. It never waits, as for a pipe that nobody writes to.
func Read(file string) ([]byte, error) {
	f, err := os.OpenFile(file, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, attach.ErrUnreadable
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil || len(raw) > maxFile {
		return nil, attach.ErrUnreadable
	}
	return raw, nil
}

// Write makes a file of herdsman's own that only this person can read. It takes
// the place of nothing.
func Write(file string, raw []byte) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Close()); err != nil {
		_ = os.Remove(file)
	}
	return err
}

// ReadIfThere returns nothing for a file that is not there.
func ReadIfThere(file string) ([]byte, error) {
	raw, err := Read(file)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return nil, nil
	case err != nil:
		return nil, attach.ErrUnreadable
	}
	return raw, nil
}

// realPath is a path without links, so that two names of one folder are the same.
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return filepath.Clean(path)
}

// parents are the folders from dir upwards that can have a repository's settings.
// The ones in the home folder are the person's own.
func parents(dir, home string) (out []string) {
	home = realPath(home)
	for dir = realPath(dir); ; dir = filepath.Dir(dir) {
		if dir != home {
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
