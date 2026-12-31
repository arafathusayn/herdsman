package daemon

import (
	"errors"
	"fmt"
	"os"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/gitrefs"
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

// liveAgent says which agent of the task, or of the folder, still runs on
// herdr-core, or "". The process decides and not the record's state. The ledger
// does not see an agent that has left the worktree.
func (r *repository) liveAgent(task, path string) (string, error) {
	rows, err := r.service.executions()
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAgentsUnread, err)
	}
	procs := r.service.Procs
	if procs == nil {
		procs = core.SystemProcs{}
	}
	for _, row := range rows {
		if row.Backend != runtime.BackendCore || row.Route != "" || row.Role != "task-agent" ||
			(row.Agent != task || !gitrefs.SamePlace(row.Repo, r.main)) && (path == "" || !gitrefs.SamePlace(row.Cwd, path)) {
			continue
		}
		e := executionOf(row)
		alive, err := core.Alive(procs, e.Evidence)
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
func (r *repository) refuseOldAgent(task, path string) error {
	_, missing := os.Lstat(path)
	for _, row := range r.rows {
		if row.Record != nil && row.Task == task && row.Path != path || missing == nil && gitrefs.SamePlace(row.Path, path) {
			return nil
		}
	}
	reason, err := r.liveAgent(task, "")
	if err == nil && reason != "" {
		err = errors.New(reason)
	}
	return err
}
