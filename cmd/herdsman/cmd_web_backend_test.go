package main

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/hc/hctest"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// idleDaemon answers that nothing runs.
type idleDaemon struct{}

func (idleDaemon) Executions(context.Context) ([]*daemonv1.Execution, error) { return nil, nil }
func (idleDaemon) Starts(context.Context) ([]*daemonv1.RouteStart, error)    { return nil, nil }

// webSockets points both servers at sockets; an empty one is not running.
func webSockets(t *testing.T, core, classic string) {
	t.Helper()
	for name, socket := range map[string]string{"HC_SOCKET": core, "HERDR_SOCKET_PATH": classic} {
		if socket == "" {
			socket = "/nonexistent/none.sock"
		}
		t.Setenv(name, socket)
	}
}

func TestTheWebQuestionRecommendsCoreWhereItRuns(t *testing.T) {
	core := hctest.Start(t)
	core.Add(nil)
	webSockets(t, core.Socket, "")
	spec := newWebServers(true, idleDaemon{}).question(t.Context(), "", []string{"--port", "0"})
	view := spec.Form.View()
	first, second := strings.Index(view, "herdr-core"), strings.Index(view, "herdr-tui")
	if first < 0 || second < first || !strings.Contains(view, "(recommended)") || !strings.Contains(view, "running, 1 terminal") || !strings.Contains(view, "not running") {
		t.Errorf("question:\n%s", view)
	}
	if got := spec.Args(spec.Form.Values()); !slices.Equal(got, []string{"web", "--backend", "herdr-core", "--port", "0"}) {
		t.Errorf("Enter alone runs %q", got)
	}

	view = newWebServers(false, idleDaemon{}).question(t.Context(), "", nil).Form.View()
	if strings.Index(view, "herdr-tui") > strings.Index(view, "herdr-core") || !strings.Contains(view, "running, 1 terminal") {
		t.Errorf("question where core cannot run:\n%s", view)
	}
	webSockets(t, "", "")
	if view = newWebServers(false, idleDaemon{}).question(t.Context(), "", nil).Form.View(); !strings.Contains(view, "supported only on a Mac") {
		t.Errorf("question where core cannot run and does not:\n%s", view)
	}
	for _, r := range core.Requests() {
		if r.Method != "hello" && r.Method != "terminal.list" {
			t.Errorf("the check asked core to %s", r.Method)
		}
	}
}

func TestTheWebQuestionIsAskedOnlyAtATerminal(t *testing.T) {
	webSockets(t, "", "")
	servers := newWebServers(true, idleDaemon{})
	ran, _, opens := stubForms(t, true, []string{"web", "--backend", "herdr-tui"}, true, nil)
	if asked, err := servers.ask("", nil, io.Discard); !asked || err != nil || *opens != 1 || len(*ran) != 3 {
		t.Errorf("at a terminal: %v %v, opened %d, ran %q", asked, err, *opens, *ran)
	}
	ran, _, _ = stubForms(t, true, nil, false, nil)
	var out bytes.Buffer
	if asked, err := servers.ask("", nil, &out); !asked || err != nil || len(*ran) != 0 || !strings.Contains(out.String(), "canceled") {
		t.Errorf("canceled: %v %v, ran %q, said %q", asked, err, *ran, out.String())
	}
	_, _, opens = stubForms(t, false, nil, false, nil)
	if asked, err := servers.ask("", nil, io.Discard); asked || err != nil || *opens != 0 {
		t.Errorf("without a terminal: %v %v, opened %d", asked, err, *opens)
	}
}

// The chosen server is the only one tried, even while the other one runs.
func TestTheWebAppNeverSwitchesServers(t *testing.T) {
	core, classic := hctest.Start(t), herdrtest.Start(t)
	servers := newWebServers(true, idleDaemon{})
	webSockets(t, "", classic.Socket)
	if _, _, _, err := servers.connect(t.Context(), "herdr-core", ""); err == nil || !strings.Contains(err.Error(), "herdr-core is not running") || !strings.Contains(err.Error(), "Herdr.app") {
		t.Errorf("core: %v", err)
	}
	webSockets(t, core.Socket, "")
	if _, _, _, err := servers.connect(t.Context(), "herdr-tui", ""); err == nil || !strings.Contains(err.Error(), "herdr-tui is not running") {
		t.Errorf("classic: %v", err)
	}
	if b, pong, socket, err := servers.connect(t.Context(), "herdr-core", ""); err != nil || b == nil || pong.Version == "" || socket != core.Socket {
		t.Errorf("core: %v %+v %s %v", b, pong, socket, err)
	}
	// An explicit choice counts on every platform, as for a route.
	if _, _, _, err := newWebServers(false, idleDaemon{}).connect(t.Context(), "herdr-core", ""); err != nil {
		t.Errorf("a core that answers on another platform: %v", err)
	}
}

func TestWithoutATerminalTheWebAppUsesTheConfiguredServer(t *testing.T) {
	stubForms(t, false, nil, false, nil) // no daemon
	if got := defaultWebBackend("herdr-core", io.Discard); got != "herdr-core" {
		t.Errorf("configured: %s", got)
	}
	var said bytes.Buffer
	if got := defaultWebBackend("", &said); got != "herdr-tui" || !strings.Contains(said.String(), "--backend") {
		t.Errorf("no daemon: %s, said %q", got, said.String())
	}
}

func TestWebRefusesAnUnknownBackend(t *testing.T) {
	// An empty name is one too, or the answer to the question would be lost.
	_, _, opens := stubForms(t, true, nil, false, nil)
	for _, args := range [][]string{{"--backend", "tmux"}, {"--backend="}, {"--backend", "herdr-core", "--backend="}} {
		if err := runWeb(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "herdr-core") || *opens != 0 {
			t.Errorf("%q: %v, asked %d times", args, err, *opens)
		}
	}
}
