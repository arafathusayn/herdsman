package route_test

import (
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/route"
)

func TestCoreTerminalCommand(t *testing.T) {
	cases := []struct {
		program, want string
	}{
		// A shell waiting for a person to type.
		{"/bin/zsh -l", ""},
		{"-zsh", ""},
		{"zsh", ""},
		{"bash -il", ""},
		{"/opt/homebrew/bin/fish --login", ""},
		// A program run directly.
		{"herdsman up r -p x", "herdsman"},
		{"/usr/bin/env herdsman up r", "env"},
		// A shell that runs a command string or a script.
		{"/bin/sh -c herdsman up r", "sh"},
		{"/bin/bash -lc herdsman up r", "bash"},
		{"/bin/bash /tmp/start-route.sh", "bash"},
		{"fish -cherdsman", "fish"},
		{"fish --command=herdsman", "fish"},
		{"fish --init-command=herdsman", "fish"},
		{"fish -Cherdsman", "fish"},
		{"", "unknown"},
	}
	for _, tc := range cases {
		if got := route.CoreTerminalCommand(herdr.Process{Command: tc.program}); got != tc.want {
			t.Errorf("CoreTerminalCommand(%q) = %q, want %q", tc.program, got, tc.want)
		}
	}
}

func TestCoreTerminalCommandReadsAPathWithSpaces(t *testing.T) {
	for _, tc := range []struct{ name, args, want string }{
		{"/x/My Tools/zsh", " -l", ""},
		{"/x/My Tools/zsh", " /tmp/start-route.sh", "zsh"},
		{"/x/My Tools/zsh", " -c herdsman up r", "zsh"},
		{"/x/zsh -l/tool", "", "tool"},
	} {
		if got := route.CoreTerminalCommand(herdr.Process{Name: tc.name, Command: tc.name + tc.args}); got != tc.want {
			t.Errorf("%q%q = %q, want %q", tc.name, tc.args, got, tc.want)
		}
	}
}
