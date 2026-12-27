package hooks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CommandResult is how one command ended. Exit is -1 when it was killed.
type CommandResult struct {
	Name       string  `json:"name"`
	Command    string  `json:"command"`
	Exit       int     `json:"exit"`
	TimedOut   bool    `json:"timed_out,omitempty"`
	DurationMS float64 `json:"duration_ms"`
	Log        string  `json:"log"`

	refused error // Why the command was never started.
}

// Result is one run of a hook, kept beside its logs.
type Result struct {
	Hook     string          `json:"hook"`
	Task     string          `json:"task"`
	OK       bool            `json:"ok"`
	Commands []CommandResult `json:"commands"`
	File     string          `json:"file"`
}

// FailedError names the command that stopped a hook.
type FailedError struct {
	Hook string
	Name string
	Exit int
}

func (e *FailedError) Error() string {
	return fmt.Sprintf("hook %s: command %q failed with exit %d", e.Hook, e.Name, e.Exit)
}

func writeResult(result *Result) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(result.File, append(data, '\n')); err != nil {
		return fmt.Errorf("hooks: write result: %w", err)
	}
	return nil
}

// replaceFile writes a file in one step: another process, such as herdsman trace
// while a hook runs in the background, finds all of it or nothing.
func replaceFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*") // mode 600
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// safeName makes one path component out of a name a configuration chose.
func safeName(name string) string {
	cleaned := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			return r
		}
		return '_'
	}, name)
	if cleaned == "" || cleaned[0] == '.' {
		return "_" + cleaned
	}
	return cleaned
}

func commandLog(runDir string, step int, name string) string {
	return filepath.Join(runDir, fmt.Sprintf("%02d-%s.log", step, safeName(name)))
}
