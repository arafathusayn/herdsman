package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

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
	env := daemonEnv(stdin, stdout, stderr)
	env.Attended = daemon.IsTerminal(stdout) && daemon.IsTerminal(stdin)
	env.Watch = watchDaemon
	return daemon.RunDaemon(env, args)
}

// daemonEnv is what the daemon's commands need of this process.
func daemonEnv(stdin io.Reader, stdout, stderr io.Writer) *daemon.AdminEnv {
	return &daemon.AdminEnv{Getenv: os.Getenv, LookupEnv: os.LookupEnv, Stdin: stdin, Stdout: stdout, Stderr: stderr,
		Version: daemonVersion(), Executable: executable(), Called: calledPath(os.Args[0])}
}

// notStarted is in the text of up when it does not start the daemon by itself.
const notStarted = daemon.NotStarted

// daemonAdvice is about the daemon that the environment names.
func daemonAdvice() daemon.Advice { return daemonEnv(nil, nil, nil).Advice("") }

// daemonEndLimit is more than the sum of the steps of the daemon's stop.
const daemonEndLimit = 20 * time.Second

// watchDaemon is the watchdog of daemon run. Its clients hold connections
// open, so the open files are left out.
func watchDaemon(privateHome string, stderr io.Writer, stop func()) (daemon.Watch, int) {
	return startWatchdog(watched{command: "daemon run", privateHome: privateHome, stderr: stderr, stop: stop, noFDS: true,
		limit: daemonEndLimit, signals: []os.Signal{os.Interrupt, syscall.SIGTERM}})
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
