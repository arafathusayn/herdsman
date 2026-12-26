package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/tui"
	"github.com/arafathusayn/herdsman/internal/tui/forms"
	"github.com/arafathusayn/herdsman/internal/web"
	"github.com/arafathusayn/herdsman/internal/web/webcore"
	"github.com/arafathusayn/herdsman/sdk/client"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// webServer is one server that the web app can show. Everything that differs
// between servers is a field here, so the code below names none of them.
type webServer struct {
	backend string
	// limit is what a person should know when it does not run here, or "".
	limit  string
	socket func(session string) (string, error)
	// running says in a few words that it answers. It starts nothing.
	running func(ctx context.Context, socket string) (string, error)
	connect func(ctx context.Context, socket string) (web.Backend, herdr.Pong, error)
	// start says how a person starts it.
	start string
}

// webServers lists them, the recommended one first.
type webServers []webServer

// probeTimeout bounds how long a server that hangs holds the question back.
const probeTimeout = 2 * time.Second

func newWebServers(coreSupported bool, daemon webcore.Daemon) webServers {
	core := webServer{
		backend: runtime.BackendCore,
		socket:  hc.SocketPath,
		running: func(ctx context.Context, socket string) (string, error) {
			n, err := webcore.Running(ctx, socket)
			return runningWith(n, "terminal"), err
		},
		connect: func(ctx context.Context, socket string) (web.Backend, herdr.Pong, error) {
			c, err := webcore.Connect(ctx, socket, daemon)
			if err != nil {
				return nil, herdr.Pong{}, err
			}
			return c, c.Pong(), nil
		},
		start: "open Herdr.app",
	}
	classic := webServer{
		backend: runtime.BackendTUI,
		socket:  herdr.SocketPath,
		running: func(ctx context.Context, socket string) (string, error) {
			c := herdr.New(socket)
			if _, err := c.Check(ctx); err != nil {
				return "", err
			}
			snap, err := c.Snapshot(ctx)
			return runningWith(len(snap.Panes), "pane"), err
		},
		connect: func(ctx context.Context, socket string) (web.Backend, herdr.Pong, error) {
			c := herdr.New(socket)
			pong, err := c.Check(ctx)
			return c, pong, err
		},
		start: "run herdr in a terminal",
	}
	if !coreSupported {
		core.limit = "it is supported only on a Mac with Apple silicon"
		return webServers{classic, core}
	}
	return webServers{core, classic}
}

func runningWith(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("running, %d %s", n, what)
}

// webDaemon asks this account's daemon. It dials for each question, so a daemon
// that starts later is found.
type webDaemon struct{}

func (webDaemon) Executions(ctx context.Context) ([]*daemonv1.Execution, error) {
	c, err := client.Dial(client.Options{})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	list, err := c.Runtime.ListExecutions(ctx, &daemonv1.RuntimeServiceListExecutionsRequest{})
	return list.GetExecutions(), err
}

func (webDaemon) Starts(ctx context.Context) ([]*daemonv1.RouteStart, error) {
	c, err := client.Dial(client.Options{})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	list, err := c.Route.List(ctx, &daemonv1.RouteServiceListRequest{})
	return list.GetStarts(), err
}

// notRunning says whether err is a server that is not there, and not one that
// answered something wrong.
func notRunning(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

// state says in a few words whether a session of the server answers now.
func (s webServer) state(ctx context.Context, session string) string {
	socket, err := s.socket(session)
	if err == nil {
		ctx, cancel := context.WithTimeout(ctx, probeTimeout)
		defer cancel()
		var running string
		if running, err = s.running(ctx, socket); err == nil {
			return running
		}
	}
	if notRunning(err) {
		return "not running" + s.hint()
	}
	return "no usable answer: " + firstLine(err.Error())
}

func (s webServer) hint() string {
	if s.limit == "" {
		return ""
	}
	return "; " + s.limit
}

// question asks every server for its state, at once, and returns the form.
func (list webServers) question(ctx context.Context, session string, args []string) forms.Spec {
	options := make([]forms.WebServer, len(list))
	var wg sync.WaitGroup
	for i, s := range list {
		wg.Go(func() { options[i] = forms.WebServer{Backend: s.backend, State: s.state(ctx, session)} })
	}
	wg.Wait()
	return forms.Web(forms.WebDefaults{Common: forms.Common{Style: tui.NewStyle(os.Getenv)}, Servers: options, Args: args})
}

// ask lets a person pick the server, and runs the command again with the
// answer. It reports false when nobody is there to ask.
func (list webServers) ask(session string, args []string, stdout io.Writer) (bool, error) {
	in, out, ok := formTerminals(os.Stdin, stdout)
	if !ok {
		return false, nil
	}
	ctx := context.Background()
	argv, submitted, err := openForm(ctx, list.question(ctx, session, args), in, out, os.Getenv("TERM") == "dumb")
	switch {
	case err != nil:
		return true, err
	case !submitted:
		fmt.Fprintln(stdout, "canceled, nothing ran")
		return true, nil
	}
	return true, execVerb(argv)
}

// connect connects to the named server and to no other.
func (list webServers) connect(ctx context.Context, backend, session string) (b web.Backend, pong herdr.Pong, socket string, err error) {
	for _, s := range list {
		if s.backend != backend {
			continue
		}
		if socket, err = s.socket(session); err != nil {
			return nil, pong, "", err
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		b, pong, err = s.connect(ctx, socket)
		if err != nil && notRunning(err) {
			err = fmt.Errorf("%s is not running (%s): %s, then try again%s", backend, socket, s.start, s.hint())
		}
		return b, pong, socket, err
	}
	return nil, pong, "", badArgument("--backend %q must be one of %s", backend, strings.Join(runtime.Backends, ", "))
}

// defaultWebBackend is the server when nobody can be asked: the one that new
// routes use. A daemon that does not answer leaves herdr-tui, which was the
// only server before there was a choice.
func defaultWebBackend(configured string, stderr io.Writer) string {
	if configured != "" {
		return configured
	}
	service, done, err := dialRuntime()
	if err == nil {
		defer done()
		ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
		defer cancel()
		var def *daemonv1.RuntimeServiceGetDefaultResponse
		if def, err = service.GetDefault(ctx, &daemonv1.RuntimeServiceGetDefaultRequest{}); err == nil && def.GetBackend() != "" {
			return def.GetBackend()
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "herdsman web: using %s, because the daemon did not say which server is the default (%s); --backend names one\n", runtime.BackendTUI, firstLine(err.Error()))
	}
	return runtime.BackendTUI
}
