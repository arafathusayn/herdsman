package keyring_test

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/identity/keyring"
)

func TestAProbeFindsWhyAKeychainDoesNotWork(t *testing.T) {
	type answer struct {
		out, errs string
		code      int
		err       error
	}
	nothing := answer{code: 1}
	for name, c := range map[string]struct {
		os      string
		answers map[string]answer
		want    error
	}{
		"macOS, open":                 {"darwin", map[string]answer{"/usr/bin/security": {errs: "Keychain \"<NULL>\" no-timeout"}}, nil},
		"macOS, locked":               {"darwin", map[string]answer{"/usr/bin/security": {errs: "User interaction is not allowed.", code: 36}}, keyring.ErrLocked},
		"Linux, open":                 {"linux", map[string]answer{"secret-tool": nothing, "busctl": {out: "b false\n"}}, nil},
		"Linux, locked":               {"linux", map[string]answer{"secret-tool": nothing, "busctl": {out: "b true\n"}}, keyring.ErrLocked},
		"Linux, nobody can tell":      {"linux", map[string]answer{"secret-tool": nothing, "busctl": {err: exec.ErrNotFound}}, keyring.ErrUnknown},
		"Linux, no default keyring":   {"linux", map[string]answer{"secret-tool": nothing, "busctl": {errs: "Unknown object", code: 1}}, keyring.ErrUnknown},
		"Linux, no secret-tool":       {"linux", map[string]answer{"secret-tool": {err: exec.ErrNotFound}}, keyring.ErrNoTool},
		"Linux, no session bus":       {"linux", map[string]answer{"secret-tool": {errs: "secret-tool: Cannot autolaunch D-Bus without X11 $DISPLAY", code: 1}}, keyring.ErrNoSession},
		"Linux, a bus and no keyring": {"linux", map[string]answer{"secret-tool": {errs: "secret-tool: The name org.freedesktop.secrets was not provided by any .service files", code: 1}}, keyring.ErrNoKeyring},
	} {
		s := keyring.Store{OS: c.os, Service: "herdsman/usage", Run: func(_ context.Context, stdin, name string, args ...string) (string, string, int, error) {
			for _, reads := range []string{"-w", "sign-in", "store", "clear", "-i"} {
				if stdin != "" || strings.Contains(" "+strings.Join(args, " ")+" ", " "+reads) {
					t.Errorf("%s: the probe touches an item: %s %q", name, name, args)
				}
			}
			a, ok := c.answers[name]
			if !ok {
				t.Errorf("it starts %s", name)
			}
			return a.out, a.errs, a.code, a.err
		}}
		if err := s.Probe(t.Context()); !errors.Is(err, c.want) || (err == nil) != (c.want == nil) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	// One that waits for the password is locked.
	for _, os := range []string{"darwin", "linux"} {
		ctx, cancel := context.WithCancel(t.Context())
		s := keyring.Store{OS: os, Run: func(ctx context.Context, _, _ string, _ ...string) (string, string, int, error) {
			cancel()
			return "", "", 0, ctx.Err()
		}}
		if err := s.Probe(ctx); !errors.Is(err, keyring.ErrLocked) {
			t.Errorf("%s: %v", os, err)
		}
	}
}
