package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/arafathusayn/herdsman/internal/daemon"
)

func init() {
	register(command{name: "daemon", summary: "The per-user message channel daemon: run|install|uninstall|start|stop|restart|status|route|setup|pair|credential.", help: daemon.DaemonHelp, run: runDaemon})
}

// daemonVersion is this binary's version as the daemon handshake compares
// it (5.6).
func daemonVersion() string { return daemon.BuildVersion(version, commit) }

// calledPath is the absolute path that name, this process's first argument,
// was found by, with its links kept: a package manager's link stays when the
// version's folder it leads to is replaced. A name that does not lead to the
// running binary gives the binary's own file.
func calledPath(name string) string {
	self := executable()
	p, err := exec.LookPath(name)
	if err != nil {
		return self
	}
	if p, err = filepath.Abs(p); err != nil {
		return self
	}
	if file, err := filepath.EvalSymlinks(p); err != nil || file != self {
		return self
	}
	return p
}

func runDaemon(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return daemon.RunDaemon(&daemon.AdminEnv{Getenv: os.Getenv, Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Version: daemonVersion(), Executable: executable(), Called: calledPath(os.Args[0]), Attended: isTerminal(stdout) && stdinTerminal(stdin)}, args)
}

func stdinTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
