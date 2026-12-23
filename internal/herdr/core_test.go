package herdr_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

func TestIsCore(t *testing.T) {
	cases := []struct {
		command string
		want    bool
	}{
		// A holder and a server, under each name the program is installed as.
		{"/opt/bin/hc hold --socket /run/herdr-core/default.holder.3cd8168b.sock", true},
		{"/opt/bin/herdr-core hold --socket /state/herdr-core/default/default.holder.8f6529c6.sock", true},
		{"/opt/bin/hc --hc-launchd /tmp/hc-launchd-1/ready", true},
		{"/opt/bin/herdr-core serve", true},
		// The arguments are not read: a renamed subcommand is still herdr-core.
		{"hc keep-terminals", true},
		{"hc", true},
		// Another program, or a script that only carries the name.
		{"/usr/bin/hcl fmt", false},
		{"/bin/bash /opt/bin/hc", false},
		{"herdsman hold", false},
		{"/bin/zsh -l", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := (herdr.Process{Command: tc.command}).IsCore(); got != tc.want {
			t.Errorf("IsCore of %q = %v, want %v", tc.command, got, tc.want)
		}
	}
}

// The app's holder runs from a bundle with a space in its name.
func TestSplitAProgramPathWithSpaces(t *testing.T) {
	const app = "/Users/u/.local/share/herdr-core/active/Herdr Core.app/Contents/MacOS/herdr-core"
	for _, tc := range []struct {
		title, name, command, program string
		args                          []string
		core                          bool
	}{
		{"the app's holder", app, app + " hold --socket /s", app, []string{"hold", "--socket", "/s"}, true},
		{"no arguments", app, app, app, nil, true},
		{"a short name", "hc", "/opt/bin/hc hold", "/opt/bin/hc", []string{"hold"}, true},
		{"a script that carries the name", "/bin/bash", "/bin/bash /x/A B.app/Contents/MacOS/hc up", "/bin/bash", []string{"/x/A", "B.app/Contents/MacOS/hc", "up"}, false},
		{"a name the line does not start with", "/x/A B/hc", "/bin/bash /x/A B/hc", "/bin/bash", []string{"/x/A", "B/hc"}, false},
		{"a name longer than the line", "/x/A B/hc", "/x/A", "/x/A", nil, false},
		{"another program in a bundle", "/x/A B.app/Contents/MacOS/b", "/x/A B.app/Contents/MacOS/b hc", "/x/A B.app/Contents/MacOS/b", []string{"hc"}, false},
		{"nothing", "", "", "", nil, false},
	} {
		p := herdr.Process{Name: tc.name, Command: tc.command}
		program, args := p.Split()
		if program != tc.program || !slices.Equal(args, tc.args) || p.IsCore() != tc.core {
			t.Errorf("%s: %q %q core=%v, want %q %q core=%v", tc.title, program, args, p.IsCore(), tc.program, tc.args, tc.core)
		}
	}
}

func TestProcessNameOfThisProcess(t *testing.T) {
	name, err := herdr.ProcessName(context.Background(), os.Getpid())
	if err != nil || !strings.HasPrefix(filepath.Base(os.Args[0]), filepath.Base(name)) {
		t.Fatalf("got %q, %v; want the name of %s", name, err, os.Args[0])
	}
}
