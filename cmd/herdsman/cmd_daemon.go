package main

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/doctor"
	"github.com/arafathusayn/herdsman/internal/routedb"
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
		Version: daemonVersion(), Executable: executable(), Called: calledPath(os.Args[0]), Attended: isTerminal(stdout) && stdinTerminal(stdin),
		WatchdogControl: func(ctx context.Context, stateDir string, errOut io.Writer, stop func()) func() {
			// The daemon serves clients that hold connections and streams open: no descriptor check.
			// admincli.go validated HERDSMAN_WATCHDOG before this hook; the ignored code is unreachable.
			h, _ := startWatchdog(ctx, "daemon run", "idle", stateDir, os.Getenv, errOut, func() <-chan struct{} { stop(); return nil }, true)
			if h == nil {
				return nil
			}
			return h.Finish
		}}, args)
}

// staleSetups lists, for the doctor, the routes of this account's private
// home whose setup proof is stale. It only reads their files.
func staleSetups() ([]doctor.Setup, error) {
	home, err := routedb.PrivateHome("", os.Getenv)
	if err != nil {
		return nil, err
	}
	stale, err := daemon.StaleSetups(home, executable())
	var out []doctor.Setup
	for _, s := range stale {
		out = append(out, doctor.Setup{Route: s.Route, Command: s.Command, Note: s.Note, Detail: s.String()})
	}
	return out, err
}

func stdinTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
