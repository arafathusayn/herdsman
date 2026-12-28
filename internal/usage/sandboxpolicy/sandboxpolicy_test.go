package sandboxpolicy_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/sandboxpolicy"
)

func TestCheck(t *testing.T) {
	for name, c := range map[string]struct {
		script           string
		refused, unknown bool
	}{
		"allowed":            {script: `echo '{"allowed":true}'; echo 'an update is there'`},
		"denied":             {script: `echo '{"allowed":false}'`, refused: true},
		"denied, exit 1":     {script: `echo '{"allowed":false}'; exit 1`, refused: true},
		"allowed but failed": {script: `echo '{"allowed":true}'; exit 1`, unknown: true},
		"no JSON":            {script: `echo yes`, unknown: true},
		"another JSON":       {script: `echo '{}'`, unknown: true},
		"it hangs":           {script: `sleep 30`, unknown: true},
		"a child hangs":      {script: `sleep 30 & sleep 30`, unknown: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			asked := filepath.Join(dir, "asked")
			script := "#!/bin/sh\necho \"$@\" >>'" + asked + "'\n" + c.script + "\n"
			if err := os.WriteFile(filepath.Join(dir, "sbx"), []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			wait := 10 * time.Second
			if strings.Contains(c.script, "sleep") {
				wait = 500 * time.Millisecond
			}
			began := time.Now()
			err := sandboxpolicy.Check(t.Context(), []string{"PATH=" + dir + ":/usr/bin:/bin"}, "14318", wait)
			_, refused := errors.AsType[*sandboxpolicy.RefusedError](err)
			_, unknown := errors.AsType[*sandboxpolicy.NoAnswerError](err)
			if refused != c.refused || unknown != c.unknown || (err != nil) != (refused || unknown) {
				t.Errorf("%v", err)
			}
			if took := time.Since(began); took > 9*time.Second {
				t.Errorf("it took %v", took)
			}
			// It asks once and changes nothing.
			if raw, _ := os.ReadFile(asked); string(raw) != "policy check network --json localhost:14318\n" {
				t.Errorf("%q", raw)
			}
		})
	}
	if _, unknown := errors.AsType[*sandboxpolicy.NoAnswerError](sandboxpolicy.Check(t.Context(), []string{"PATH=/nowhere"}, "1", time.Second)); !unknown {
		t.Error("without the program")
	}
}
