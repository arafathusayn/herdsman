// Package sandboxpolicy asks Docker's sandbox program whether a sandbox may reach a
// port of this machine. It only asks. It never adds or changes a rule.
package sandboxpolicy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Wait is how long the answer may take. The start of the session waits for it.
const Wait = 3 * time.Second

// RefusedError says that the policy does not let a sandbox reach the target.
type RefusedError struct{ Target string }

func (e *RefusedError) Error() string {
	return "Docker's sandbox policy does not let a sandbox reach " + e.Target + "; to allow it: sbx policy allow network " + e.Target
}

// NoAnswerError says that the policy could not be asked.
type NoAnswerError struct{ Target, Why string }

func (e *NoAnswerError) Error() string {
	return fmt.Sprintf("whether a sandbox may reach %s is not known: %s; to look: sbx policy check network %s", e.Target, e.Why, e.Target)
}

// Check returns nil when the policy lets a sandbox reach a port of this machine. env
// is the environment of the session, whose PATH has the program.
func Check(ctx context.Context, env []string, port string, wait time.Duration) error {
	target := "localhost:" + port
	program := find(env)
	if program == "" {
		return &NoAnswerError{target, "sbx is not on the PATH"}
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	cmd := exec.CommandContext(ctx, program, "policy", "check", "network", "--json", target)
	cmd.Env = env
	cmd.WaitDelay = 100 * time.Millisecond // Its children can hold the output open.
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return &NoAnswerError{target, "sbx did not answer in time"}
	}
	var answer struct {
		Allowed *bool `json:"allowed"`
	}
	// More text can follow, such as the news of an update.
	if json.NewDecoder(bytes.NewReader(out)).Decode(&answer) != nil || answer.Allowed == nil {
		return &NoAnswerError{target, "sbx gave no answer that can be read"}
	}
	switch {
	case !*answer.Allowed:
		return &RefusedError{target}
	case err != nil:
		return &NoAnswerError{target, "sbx failed"}
	}
	return nil
}

func find(env []string) string {
	path := ""
	for _, assignment := range env {
		if v, ok := strings.CutPrefix(assignment, "PATH="); ok {
			path = v
		}
	}
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		if program, err := exec.LookPath(filepath.Join(dir, "sbx")); err == nil {
			return program
		}
	}
	return ""
}
