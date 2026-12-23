package herdr

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// CoreNames lists the names herdr-core's program runs under. Its server and
// the holder of each terminal show one of them in the process table: the name
// they were started with.
var CoreNames = []string{"hc", "herdr-core"}

// Process is a row of the process table, as ps prints it.
type Process struct {
	// Name is the comm column: the program's whole path on macOS, a short name
	// without its folder on Linux.
	Name string
	// Command is the command column: the program and its arguments, joined by
	// spaces.
	Command string
}

// ProcessName reads the comm column of a process.
func ProcessName(ctx context.Context, pid int) (string, error) {
	out, err := exec.CommandContext(ctx, "ps", "-o", "comm=", "-p", strconv.Itoa(pid)).Output()
	return strings.TrimSpace(string(out)), err
}

// Split parts the command line into the program and its arguments. The line
// alone does not say where a path with a space in it ends, as in "Herdr
// Core.app/Contents/MacOS/herdr-core hold", so the name decides when the line
// starts with it. Otherwise the program is the first word.
func (p Process) Split() (program string, args []string) {
	name := strings.Fields(p.Name)
	words := strings.Fields(p.Command)
	if len(words) == 0 {
		return "", nil
	}
	n := 1
	if len(name) > 1 && len(name) <= len(words) && slices.Equal(name, words[:len(name)]) {
		n = len(name)
	}
	return strings.Join(words[:n], " "), words[n:]
}

// IsCore reports whether the process belongs to herdr-core: its server, or a
// holder, the process that owns a terminal and is the parent of the terminal's
// program.
//
// Only the program's name is read. The name is what herdr-core shows today,
// not a promise it makes, so `herdsman doctor` checks it against the holders
// a running core reports.
func (p Process) IsCore() bool {
	program, _ := p.Split()
	return slices.Contains(CoreNames, filepath.Base(program))
}
