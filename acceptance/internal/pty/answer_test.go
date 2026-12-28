package pty

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestYesAnswersEachQuestionAtATerminal(t *testing.T) {
	cmd := exec.Command("sh", "-c", `test -t 0 && test -t 1 || exit 9
for q in one two; do printf '%s? [y/N] ' $q; read a; echo "$q=$a"; done; exit 3`)
	screen, err := Yes(cmd, 20*time.Second)
	if cmd.ProcessState.ExitCode() != 3 || !strings.Contains(screen, "one=y") || !strings.Contains(screen, "two=y") {
		t.Fatalf("%v: %q", err, screen)
	}
}

func TestYesEndsACommandThatHangs(t *testing.T) {
	start := time.Now()
	if screen, err := Yes(exec.Command("sleep", "60"), 200*time.Millisecond); err == nil || time.Since(start) > 30*time.Second {
		t.Fatalf("%v after %s: %q", err, time.Since(start), screen)
	}
}
