package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
	"github.com/arafathusayn/herdsman/internal/hc"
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

// agentOf reports whether this is an agent of the task, or of the folder, on herdr-core.
func (r *repository) agentOf(row store.Execution, task, path string) bool {
	return row.Backend == runtime.BackendCore && row.Route == "" && row.Role == "task-agent" &&
		(row.Agent == task && gitrefs.SamePlace(row.Repo, r.main) || path != "" && gitrefs.SamePlace(row.Cwd, path))
}

// liveAgent says which agent of the task, or of the folder, still runs on
// herdr-core, or "". The process decides and not the record's state. The ledger
// does not see an agent that has left the worktree.
func (r *repository) liveAgent(task, path string) (string, error) {
	rows, err := r.service.executions()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAgentsUnread, err)
	}
	for _, row := range rows {
		if !r.agentOf(row, task, path) {
			continue
		}
		e := executionOf(row)
		alive, err := core.Alive(r.procs(), e.Evidence)
		if err != nil {
			return "", fmt.Errorf("it is not known whether the agent of task %s still runs (process %d): %w", e.Agent, e.Evidence.PID, err)
		}
		if alive {
			return fmt.Sprintf("the agent of task %s still runs (terminal %s, process %d). %s", e.Agent, e.TerminalAddress, e.Evidence.PID, endTerminal(e)), nil
		}
	}
	return "", nil
}

// endTerminal is how a person ends an agent's terminal. It names the core,
// because a person's hc can lead to another one.
func endTerminal(e runtime.Execution) string {
	if e.App == nil || e.App.Socket == "" || e.TerminalAddress == "" {
		return "End it in its terminal, then try again"
	}
	return fmt.Sprintf("End it in its terminal, or with: HC_SOCKET=%s hc kill %s. Then try again", shellWord(e.App.Socket), e.TerminalAddress)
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
	reason, err := r.liveAgent(task, "")
	if err != nil {
		return err
	}
	if reason == "" {
		reason, err = r.shellOf(ctx, task, "", func(row store.Execution, _ int) bool {
			return row.DesiredState == "running" && row.PID > 0 && row.ProcessStart != ""
		})
	}
	if err == nil && reason != "" {
		err = errors.New(reason)
	}
	return err
}

// shellOf says that something runs in the terminal of an agent that is gone, or "".
// herdr-core opens a shell there after a kill by a signal and after its own restart.
// Teardown and down do not know that shell. counts chooses by the record and the
// terminal's process. A core that does not answer proves nothing, so it adds nothing.
func (r *repository) shellOf(ctx context.Context, task, path string, counts func(row store.Execution, pid int) bool) (string, error) {
	rows, err := r.service.executions()
	if err != nil {
		return "", err
	}
	for _, row := range rows {
		e := executionOf(row)
		if !r.agentOf(row, task, path) || e.App == nil || e.App.Socket == "" || e.TerminalAddress == "" {
			continue
		}
		c, err := hc.Dial(ctx, e.App.Socket, hc.Options{ExpectCore: e.EndpointID, ConnectTimeout: 2 * time.Second})
		if err != nil {
			continue
		}
		t, err := c.Get(ctx, e.TerminalAddress)
		c.Close()
		if err == nil && t.Live() && t.PID != nil && int(*t.PID) != e.Evidence.PID && counts(row, int(*t.PID)) {
			return fmt.Sprintf("the agent of task %s does not run, but its terminal %s still runs process %d, such as a shell. %s", e.Agent, e.TerminalAddress, *t.PID, endTerminal(e)), nil
		}
	}
	return "", nil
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
