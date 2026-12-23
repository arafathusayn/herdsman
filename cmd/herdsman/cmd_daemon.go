package main

import (
	"context"
	"io"
	"os"

	"github.com/arafathusayn/herdsman/internal/daemon"
)

func init() {
	register(command{name: "daemon", summary: "The per-user message channel daemon: run|install|uninstall|start|stop|restart|status|route|setup|pair|credential.", help: daemon.DaemonHelp, run: runDaemon})
}

// daemonVersion is this binary's version as the daemon handshake compares
// it (5.6).
func daemonVersion() string { return daemon.BuildVersion(version, commit) }

func runDaemon(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return daemon.RunDaemon(&daemon.AdminEnv{Getenv: os.Getenv, Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Version: daemonVersion(), Executable: executable(), Attended: isTerminal(stdout) && stdinTerminal(stdin),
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

func stdinTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}
