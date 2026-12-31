package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/hc"
	"github.com/arafathusayn/herdsman/internal/herdrapp"
	"github.com/arafathusayn/herdsman/internal/ledger"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// ErrAgentsUnread is in the error of a command that could not read the agents on record.
var ErrAgentsUnread = errors.New("the agents on record cannot be read, and one can still run")

// executions reads the agents on record. Without a daemon it only looks: it makes
// no database and converts none.
func (s *WorktreeService) executions() (rows []store.Execution, err error) {
	if s.Executions != nil {
		return s.Executions()
	}
	root, err := s.stateRoot()
	if err != nil {
		return nil, err
	}
	c, err := store.Open(accountIn(root), store.Reader, store.KindAccount)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, store.ErrSchemaOlder) && convertsNothing(root) == nil {
		return nil, nil // There is no database, or an empty file: no agent ever ran.
	} else if err != nil {
		return nil, err
	}
	defer c.Close()
	return store.Executions(c, "", "")
}

func (r *repository) procs() core.ProcessTable {
	if r.service.Procs != nil {
		return r.service.Procs
	}
	return core.SystemProcs{}
}

// agentOf reports whether this is the task's own agent on herdr-core, and else
// whether it is an agent that was started in the folder.
func (r *repository) agentOf(row store.Execution, task, path string) (own, here bool) {
	if row.Backend != runtime.BackendCore || row.Route != "" || row.Role != "task-agent" {
		return false, false
	}
	own = row.Agent == task && row.Repo != "" && gitrefs.SamePlace(row.Repo, r.main)
	return own, own || path != "" && row.Cwd != "" && gitrefs.SamePlace(row.Cwd, path)
}

// agents are those of the task and of the folder, its own first.
func (r *repository) agents(task, path string) (all []store.Execution, own int, err error) {
	rows, err := r.service.executions()
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %w", ErrAgentsUnread, err)
	}
	for _, row := range rows {
		if mine, here := r.agentOf(row, task, path); mine {
			all, own = slices.Insert(all, own, row), own+1
		} else if here {
			all = append(all, row)
		}
	}
	return all, own, nil
}

// liveAgent says which agent of the task, or of the folder, still runs on
// herdr-core, or "". The process decides and not the record's state. The ledger
// does not see an agent that has left the worktree. The first line is the reason,
// and what follows is the way on.
func (r *repository) liveAgent(ctx context.Context, task, path string) (string, error) {
	rows, own, err := r.agents(task, path)
	if err != nil {
		return "", err
	}
	for i, row := range rows {
		e, pid := executionOf(row), int(row.PID)
		alive, err := core.Alive(r.procs(), e.Evidence)
		if err != nil {
			return "", fmt.Errorf("process %d of the agent of task %s cannot be looked up, so it can still run: %w\nTry again. When this stays so, look at the process:\n  %s", pid, e.Agent, err, lookAtProcess(pid))
		}
		switch {
		case !alive:
		case i >= own:
			return fmt.Sprintf("%s, and it still runs (process %d)\nIt can be at work in another worktree. Look at it before you end it:\n  %s", otherAgent(e), pid, lookAtProcess(pid)), nil
		default:
			if t, ok, _ := r.terminalOf(ctx, e); ok && int(*t.PID) == pid {
				return fmt.Sprintf("the agent of task %s still runs (terminal %s, process %d)\nEnd it in its terminal, or with this command, and try again:\n  %s", e.Agent, t.Address, pid, killTerminal(e)), nil
			}
			return fmt.Sprintf("the agent of task %s still runs (process %d)\nherdr-core does not confirm its terminal. Look at the process before you end it, and try again:\n  %s", e.Agent, pid, lookAtProcess(pid)), nil
		}
	}
	return "", nil
}

func otherAgent(e runtime.Execution) string {
	return fmt.Sprintf("the agent of another task, %s of %s, was started in this folder (%s)", e.Agent, e.Repo, e.Cwd)
}

func lookAtProcess(pid int) string { return fmt.Sprintf("ps -o pid,lstart,command -p %d", pid) }

// killTerminal names the core, because a person's hc can lead to another one. It is
// only for a terminal that terminalOf returned.
func killTerminal(e runtime.Execution) string {
	return fmt.Sprintf("HC_SOCKET=%s hc kill %s", shellWord(e.App.Socket), e.TerminalAddress)
}

// coreWait is how long one request waits for all the cores that it asks.
const coreWait = 2 * time.Second

// terminalOf is the live terminal of an execution, as the core on record shows it
// now. Another core at the socket, or a terminal of something else at the address, is
// none. Where no core listens there is none either. A core that did not answer leaves
// it unknown, and is not asked again.
func (r *repository) terminalOf(ctx context.Context, e runtime.Execution) (t hc.Terminal, ok, known bool) {
	if e.App == nil || e.App.Socket == "" || e.EndpointID == "" || e.TerminalAddress == "" {
		return t, false, true
	}
	if r.silent[e.App.Socket] {
		return t, false, false
	}
	start := time.Now()
	defer func() { r.waited += time.Since(start) }()
	left := coreWait - r.waited
	if r.several {
		left /= 2 // A silent core leaves time for the one of the next task.
	}
	ctx, cancel := context.WithTimeout(ctx, left)
	defer cancel()
	c, err := hc.Dial(ctx, e.App.Socket, hc.Options{ExpectCore: e.EndpointID})
	if err == nil {
		t, err = c.Get(ctx, e.TerminalAddress)
		c.Close()
	}
	_, changed := errors.AsType[*hc.CoreChangedError](err)
	known = err == nil || changed || hc.IsKind(err, hc.KindNotFound) || errors.Is(err, syscall.ENOENT) || errors.Is(err, syscall.ECONNREFUSED)
	if !known {
		if r.silent == nil {
			r.silent = map[string]bool{}
		}
		r.silent[e.App.Socket] = true
	}
	return t, err == nil && t.Local() && t.Live() && t.PID != nil && t.Address == e.TerminalAddress && t.Labels[herdrapp.LabelExecution] == e.ID, known
}

// refuseOldAgent refuses a new worktree while an agent of an earlier one of the
// task runs, because the start would take that agent. When the worktree itself is
// still there, New says so, and a repeated request hears that.
func (r *repository) refuseOldAgent(ctx context.Context, task, path string) error {
	_, missing := os.Lstat(path)
	for _, row := range r.rows {
		if row.Record != nil && row.Task == task && row.Path != path || missing == nil && gitrefs.SamePlace(row.Path, path) {
			return nil
		}
	}
	reason, err := r.liveAgent(ctx, task, "")
	if err == nil && reason == "" {
		reason, err = r.shellOf(ctx, task, "", nil)
	}
	if err == nil && reason != "" {
		err = errors.New(reason)
	}
	return err
}

// shellOf says that something runs in the terminal of an agent that is gone, or "".
// herdr-core opens a shell there after a kill by a signal and after its own restart.
// Teardown and down do not know that shell. With running, only a terminal that holds
// one of these lines counts. Without, it is one that keeps a new agent from starting.
// When a core does not answer, what runs in the worktree can be in such a terminal, and
// the text says that. A new agent is not refused for it.
func (r *repository) shellOf(ctx context.Context, task, path string, running []string) (string, error) {
	rows, own, err := r.agents(task, path)
	if err != nil {
		return "", err
	}
	unknown := ""
	for i, row := range rows {
		e := executionOf(row)
		if e.Observation.Process == runtime.ProcessFinished || running == nil && (e.Desired != runtime.DesiredRunning || row.PID == 0 || row.ProcessStart == "") {
			continue
		}
		t, ok, known := r.terminalOf(ctx, e)
		if pid := firstProcess(running); !known && pid != 0 && unknown == "" {
			next := "Look"
			if r.several {
				next = "Try this task alone. When this stays so, look"
			}
			unknown = fmt.Sprintf("the plan lists process %d, and herdr-core could not confirm its terminal\nIt can be in the terminal of the agent of task %s. %s at the process before you end it:\n  %s", pid, e.Agent, next, lookAtProcess(pid))
		}
		if !ok || int64(*t.PID) == row.PID || running != nil && !r.holds(int(*t.PID), running) {
			continue
		}
		if i >= own {
			return fmt.Sprintf("%s, and its terminal %s runs process %d here\nLook into that terminal before you end anything there", otherAgent(e), t.Address, *t.PID), nil
		}
		if row.PID == 0 || row.ProcessStart == "" { // The agent registers after its setup.
			return fmt.Sprintf("the setup of the agent of task %s can still run (terminal %s, process %d)\nWait for its end and try again. When it does not end, look into that terminal before you end anything there", e.Agent, t.Address, *t.PID), nil
		}
		return fmt.Sprintf("the agent of task %s does not run, but its terminal %s still runs process %d, such as a shell\nLook into the terminal first. When nothing there is needed, end it with this command, and try again:\n  %s", e.Agent, t.Address, *t.PID, killTerminal(e)), nil
	}
	return unknown, nil
}

// firstProcess is the number of the first process in the running lines, or 0.
func firstProcess(running []string) int {
	for _, line := range running {
		if number, found := strings.CutPrefix(line, ledger.KindProcess+" "); found {
			pid, _ := strconv.Atoi(number)
			return pid
		}
	}
	return 0
}

// holds reports whether one of the running lines is the process or a child of it.
func (r *repository) holds(pid int, running []string) bool {
	for _, line := range running {
		number, _ := strings.CutPrefix(line, ledger.KindProcess+" ")
		child, err := strconv.Atoi(number)
		for depth := 0; err == nil && child > 1 && depth < 16; depth++ {
			if child == pid {
				return true
			}
			child, err = r.procs().Parent(child)
		}
	}
	return false
}
