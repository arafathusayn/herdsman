package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/coreview"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/profile"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/toolfiles"
)

func init() {
	register(command{name: "launch", summary: "Run one agent launch in a herdr-core terminal; herdr-core runs it, not a person.", help: launchHelp, run: runLaunch})
}

const launchHelp = `usage: herdsman launch --socket <path> --intent <id>
       herdsman launch --view <descriptor>

The program herdr-core starts in the terminal of a reserved launch. It proves
to the daemon that it is that terminal's process, runs the prelude, registers,
and then becomes the harness. A person never runs it; up does, through core.
The optional TUI view uses --view to attach a helper to an existing execution.
Closing that view never stops the execution.

` + watchdogHelpText + `exit codes:
  0   --view: the view was closed; a launch never exits 0, since the process
      becomes the harness
  64  usage error
  70  the daemon refused the launch
  71  a prelude step failed
  72  the launch was not registered
  73  the harness could not start
  74  the daemon's launch socket could not be reached; --view: the view failed
  76  HERDSMAN_WATCHDOG=exit: a sustained watchdog breach (--view)
`

// viewRestoreWait is how long a second signal waits for the terminal to be as
// it was before.
const viewRestoreWait = 3 * time.Second

func runLaunch(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	socket := fs.String("socket", "", "the daemon's launch socket")
	view := fs.String("view", "", "the optional TUI attachment descriptor")
	intent := fs.String("intent", "", "the reserved launch intent")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		fmt.Fprint(stderr, launchHelp)
		return launch.ExitUsage
	}
	if *view != "" && *socket == "" && *intent == "" {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		force, kill := closeOnce()
		restored, setRestored := closeOnce()
		wd, code := startWatchdog(watched{command: "launch --view", stderr: stderr, stop: cancel,
			signals: []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP},
			second: func() {
				kill()
				select {
				case <-restored:
				case <-time.After(viewRestoreWait):
				}
			}})
		if code != 0 {
			return code
		}
		defer wd.Finish()
		hooks := coreview.Hooks{Ending: wd.Ending, Force: force, Restored: setRestored, Finish: wd.Finish}
		if err := coreview.RunWith(ctx, *view, stdin, stdout, stderr, hooks); err != nil {
			if ctx.Err() != nil {
				return 0
			}
			fmt.Fprintln(stderr, err)
			return launch.ExitConnection
		}
		return 0
	}
	if *view != "" || *socket == "" || *intent == "" {
		fmt.Fprint(stderr, launchHelp)
		return launch.ExitUsage
	}
	w := &launch.Wrapper{Socket: *socket, Intent: *intent, Stderr: stderr, VerifySandbox: profile.CheckCoreLaunch, Report: reportUsage}
	return w.Main(context.Background())
}

// reportUsage joins what the person has in the tool's own files with where the
// session reports to, and writes the settings that the tool starts with.
func reportUsage(to launch.Reporting, cwd string, args, env []string) (launch.Prepared, error) {
	found, err := toolfiles.System().Find(to.Service, cwd, env)
	if err != nil {
		return launch.Prepared{}, err
	}
	read := func(name string) ([]byte, error) {
		if !filepath.IsAbs(name) {
			name = filepath.Join(cwd, name)
		}
		return toolfiles.Read(name)
	}
	s, err := attach.Attach(to.Service, attach.Start{Args: args, Env: env}, found, attach.Target{URL: to.URL, File: to.File}, read)
	if err != nil {
		return launch.Prepared{}, err
	}
	ready := launch.Prepared{Start: func(secret string) ([]string, []string) {
		return s.Args, attach.WithSecret(to.Service, s.Env, secret)
	}}
	if s.Settings != nil {
		if err := toolfiles.Write(to.File, s.Settings); err != nil {
			return launch.Prepared{}, err
		}
		ready.Discard = func() { _ = os.Remove(to.File) }
	}
	return ready, nil
}
