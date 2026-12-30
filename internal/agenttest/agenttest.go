// Package agenttest keeps a package's tests away from the agent programs that
// are installed on the machine. Running one can start its own update, reach the
// network or spend the user's credit. It keeps them away from the system's keychain
// too. Of herdsman it imports only internal/secrets, which imports nothing of it, so
// every other package can use it from its own tests.
package agenttest

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/secrets"
)

// Programs are the agent programs, and herdr, which starts them.
var Programs = []string{
	"agy", "amp", "claude", "cline", "codex", "copilot", "cursor", "cursor-agent", "devin", "droid", "gemini", "grok",
	"herdr", "hermes", "kilo", "kimi", "kiro", "letta", "maki", "mastracode", "muse", "omp", "opencode", "pi", "qodercli", "qwen",
}

// keychainTool is what secrets.System runs in every test: on macOS the real tool has a
// full path, which no stand-in in PATH can take. Main installs it. Without Main there is
// no such program, and that is an error too.
const keychainTool = "herdsman-test-keychain"

// The processes that a test starts from its own binary get it as well, before their
// TestMain runs.
func init() { secrets.SetTool(keychainTool) }

// liveEnv asks for the tests that run real programs; they are left alone.
const liveEnv = "HERDSMAN_HC_LIVE"

// Main runs a package's tests with a stand-in for each agent program first on
// PATH, and returns the exit code. A test that wants an agent gives herdsman a
// stub or puts its own program before these. One that reaches a stand-in would
// have run the real program, so the package fails and names the command. A test that
// needs a secret brings a keychain of its own, or a tool through secrets.SetTool.
func Main(m *testing.M) int {
	// A herdsman that a test builds and starts would ask the real keychain for these.
	if err := os.Unsetenv(secrets.RefsVariable); err != nil {
		return failed(err)
	}
	if os.Getenv(liveEnv) != "" {
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "agenttest")
	if err != nil {
		return failed(err)
	}
	defer os.RemoveAll(dir)
	calls, err := install(dir)
	if err != nil {
		return failed(err)
	}
	if err := os.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH")); err != nil {
		return failed(err)
	}
	code := m.Run()
	if err := check(calls); err != nil {
		return failed(err)
	}
	return code
}

func failed(err error) int {
	fmt.Fprintln(os.Stderr, "agenttest:", err)
	return 1
}

// install writes the stand-ins to dir and returns the file they record their
// calls in.
func install(dir string) (string, error) {
	calls := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho \"${0##*/} $*\" >> '" + calls + "'\necho 'a test may not run an installed agent program or read the keychain' >&2\nexit 1\n"
	for _, name := range append(slices.Clone(Programs), keychainTool) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o700); err != nil {
			return "", err
		}
	}
	return calls, nil
}

// check reports the recorded calls.
func check(calls string) error {
	text, err := os.ReadFile(calls)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return fmt.Errorf("a test ran an agent program of this machine or read its keychain; give it a stub instead:\n%s", strings.TrimSpace(string(text)))
}
