package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/coreview"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/profile"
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

exit codes:
  0   never: on success the process becomes the harness
  64  usage error
  70  the daemon refused the launch
  71  a prelude step failed
  72  the launch was not registered
  73  the harness could not start
  74  the daemon's launch socket could not be reached
`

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
		return runView(*view, stdin, stdout, stderr)
	}
	if *view != "" || *socket == "" || *intent == "" {
		fmt.Fprint(stderr, launchHelp)
		return launch.ExitUsage
	}
	w := &launch.Wrapper{Socket: *socket, Intent: *intent, Stderr: stderr, VerifySandbox: profile.CheckCoreLaunch}
	return w.Main(context.Background())
}

// runView attaches the view. A signal first ends the attachment, which puts
// the terminal back, and then the view, as that signal does by default; a
// second signal ends it at once.
func runView(path string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 1)
	for _, s := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !signal.Ignored(s) {
			signal.Notify(sigs, s)
		}
	}
	got := make(chan syscall.Signal, 1)
	go func() {
		s := <-sigs
		signal.Stop(sigs)
		got <- s.(syscall.Signal)
		cancel()
	}()
	err := coreview.Run(ctx, path, stdin, stdout, stderr)
	select {
	case s := <-got:
		_ = syscall.Kill(os.Getpid(), s)
		time.Sleep(time.Second) // the signal ends the process here
		return 128 + int(s)
	default:
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		return launch.ExitConnection
	}
	return 0
}
