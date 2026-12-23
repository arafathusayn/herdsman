package route

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/runtime"
)

func workspaceID(snapshot herdr.Snapshot, label string) string {
	for _, w := range snapshot.Workspaces {
		if w.Label == label {
			return w.ID
		}
	}
	return ""
}

func applyWorkspace(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return err
	}
	if workspaceID(snapshot, d.Workspace) != "" {
		return nil
	}
	env, err := paneEnv(deps, d)
	if err != nil {
		return err
	}
	var r struct {
		RootPane struct {
			PaneID string `json:"pane_id"`
		} `json:"root_pane"`
	}
	params := map[string]any{"label": d.Workspace, "cwd": d.paneFolder(), "focus": false, "env": env}
	if err := c.Call(ctx, "workspace.create", params, &r); err != nil {
		return err
	}
	if r.RootPane.PaneID == "" {
		return errors.New("herdr answered without a pane id")
	}
	return recordPane(d, r.RootPane.PaneID)
}

func probeWorkspace(ctx context.Context, _ Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return ops.Unknown, "", err
	}
	if workspaceID(snapshot, d.Workspace) != "" {
		return ops.Matches, "", nil
	}
	return ops.Absent, "", nil
}

func labelOf(p herdr.Pane) string {
	if p.Label == nil {
		return ""
	}
	return *p.Label
}

// groupLabels names the panes that share a tab.
var groupLabels = map[string][]string{
	"coordinators": {roleAdjutant, roleOrchestrator, labelCheckpoint},
	"services":     {labelCourier, labelCardWatch},
}

// paneFolder is the folder a step's pane opens in.
func (d stepData) paneFolder() string {
	if d.Cwd != "" {
		return d.Cwd
	}
	return d.Repo
}

// place is where the step's prelude command runs.
func (d stepData) place() launch.Place { return launch.Place{Cwd: d.paneFolder(), Env: d.Env} }

// paneRecord is the file that says how one pane was opened.
func paneRecord(d stepData, pane string) string {
	return filepath.Join(d.Folder, ".steps", "pane-id-"+url.PathEscape(pane))
}

// olderPaneRecord says how the pane with the step's label was opened, when an
// earlier version opened it and kept no record of its own.
func olderPaneRecord(d stepData) string {
	return filepath.Join(d.Folder, ".steps", "pane-label-"+d.Label)
}

// opening is a checksum of what a pane keeps from its opening for as long as it
// lives, so that the record holds no value of the environment.
func opening(d stepData) string {
	b, err := json.Marshal(struct {
		Cwd        string
		Env        map[string]string
		SecretRefs string
	}{filepath.Clean(d.paneFolder()), mergeEnv(d.Env), d.SecretRefs})
	if err != nil {
		panic(err) // the struct holds only strings
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// recordPane writes how the pane was opened. It comes before the pane gets its
// label, so a crash leaves either a record or a pane that no step takes.
func recordPane(d stepData, pane string) error {
	return writeFileNew(paneRecord(d, pane), []byte(opening(d)))
}

// openedAs says whether a record exists and whether it is of an opening as the
// step needs it.
func openedAs(d stepData, record string) (known, same bool, err error) {
	got, err := os.ReadFile(record)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false, nil
	}
	return err == nil, string(got) == opening(d), err
}

// checkOpening refuses the pane that has the step's label when it was opened
// otherwise. A pane that nothing is known of passes.
func checkOpening(d stepData, pane string) error {
	for _, record := range []string{paneRecord(d, pane), olderPaneRecord(d)} {
		known, same, err := openedAs(d, record)
		if err != nil || same {
			return err
		}
		if known {
			return fmt.Errorf("the %s pane was opened with another folder, environment or set of secrets than this start has; close it with herdr pane close %s and run up again, or put the earlier settings back", d.Label, pane)
		}
	}
	return nil
}

// ensurePane finds the pane with the step's label or makes it: an unlabeled
// pane that is recorded as opened for this is the workspace's first one, or the
// one a crash left before its rename; a pane of the same group splits, and
// otherwise the group gets a new tab. A shell keeps the folder and the
// environment it was opened with, so a pane that was opened with others is never
// used: an agent or a command would run with settings of an earlier start.
func ensurePane(ctx context.Context, deps Deps, c *herdr.Client, d stepData) (string, error) {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return "", err
	}
	workspace := workspaceID(snapshot, d.Workspace)
	if workspace == "" {
		return "", fmt.Errorf("the workspace %s is gone", d.Workspace)
	}
	var unlabeled, sibling string
	for _, p := range snapshot.Panes {
		if p.WorkspaceID != workspace {
			continue
		}
		switch label := labelOf(p); {
		case label == d.Label:
			return p.ID, checkOpening(d, p.ID)
		case label == "":
			_, same, err := openedAs(d, paneRecord(d, p.ID))
			if err != nil {
				return "", err
			}
			if same && unlabeled == "" {
				unlabeled = p.ID
			}
		case inGroup(d.Group, label):
			sibling = p.ID
		}
	}
	pane := unlabeled
	var env map[string]string
	if pane == "" {
		if env, err = paneEnv(deps, d); err != nil {
			return "", err
		}
	}
	switch {
	case pane != "":
	case sibling != "":
		var r struct {
			Pane struct {
				PaneID string `json:"pane_id"`
			} `json:"pane"`
		}
		params := map[string]any{"target_pane_id": sibling, "direction": "right", "cwd": d.paneFolder(), "focus": false, "env": env}
		if err := c.Call(ctx, "pane.split", params, &r); err != nil {
			return "", err
		}
		pane = r.Pane.PaneID
	default:
		var r struct {
			RootPane struct {
				PaneID string `json:"pane_id"`
			} `json:"root_pane"`
		}
		params := map[string]any{"workspace_id": workspace, "cwd": d.paneFolder(), "label": d.Group, "focus": false, "env": env}
		if err := c.Call(ctx, "tab.create", params, &r); err != nil {
			return "", err
		}
		pane = r.RootPane.PaneID
	}
	if pane == "" {
		return "", errors.New("herdr answered without a pane id")
	}
	if err := recordPane(d, pane); err != nil {
		return "", err
	}
	if err := c.Call(ctx, "pane.rename", map[string]any{"pane_id": pane, "label": d.Label}, nil); err != nil {
		return "", err
	}
	return pane, nil
}

func inGroup(group, label string) bool {
	for _, l := range groupLabels[group] {
		if l == label {
			return true
		}
	}
	return false
}

func applyPane(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	_, err := ensurePane(ctx, deps, c, d)
	return err
}

func probePane(ctx context.Context, _ Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return ops.Unknown, "", err
	}
	workspace := workspaceID(snapshot, d.Workspace)
	for _, p := range snapshot.Panes {
		if p.WorkspaceID == workspace && labelOf(p) == d.Label {
			return ops.Matches, "", nil
		}
	}
	return ops.Absent, "", nil
}

// sendLine submits one line in one call, so that no other input interleaves.
func sendLine(ctx context.Context, c *herdr.Client, pane, line string) error {
	return c.Call(ctx, "pane.send_input", map[string]any{"pane_id": pane, "text": line, "keys": []string{"enter"}}, nil)
}

func serviceStamp(d stepData) string {
	return stepRecord(d, "service-"+d.Label)
}

// reopenRecord is there once the service's pane is given up for another one. The
// pane that comes next is one that the route opened, also after a crash.
func reopenRecord(d stepData) string {
	return stepRecord(d, "reopen-"+d.Label)
}

// applyService starts a service in its pane, once for each pane it gets: a
// record outlives the pane when a person closes it, and goes before a new one
// is made. A checkpointer whose agent has another pane now is closed first.
func applyService(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	if exists(serviceStamp(d)) {
		v, _, err := probePane(ctx, deps, c, d)
		if err != nil {
			return err
		}
		if v == ops.Matches {
			if moved, err := targetMoved(ctx, c, d); err != nil || !moved {
				return err
			}
		}
		if err := os.WriteFile(reopenRecord(d), nil, 0o600); err != nil {
			return err
		}
		if err := closeOwnPane(ctx, deps, c, d); err != nil {
			return err
		}
		if err := removeFile(serviceStamp(d)); err != nil {
			return err
		}
	}
	pane, err := ensurePane(ctx, deps, c, d)
	if err != nil {
		return err
	}
	if exists(reopenRecord(d)) {
		if known, err := ownPane(d, pane); err != nil || !known {
			return errors.Join(err, notOwnPane(d, pane))
		}
	}
	line, target := d.Line, ""
	if d.Label == labelCheckpoint {
		record, err := c.AgentGet(ctx, d.Name)
		if err != nil {
			return fmt.Errorf("agent %s: %w", d.Name, err)
		}
		target = record.PaneID
		line = "TARGET=" + target + " INTERVAL=1800 LIMIT=1000000 " + line
	}
	if err := sendLine(ctx, c, pane, line); err != nil {
		return err
	}
	return writeFileNew(serviceStamp(d), []byte(target))
}

// closeOwnPane closes the pane with the step's label if the route opened it. A
// person can have given the label to a pane of their own, before this looked or
// since, and that one is neither closed nor used.
func closeOwnPane(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	pane, err := labelledPane(ctx, c, d.Workspace, d.Label)
	if err != nil || pane == "" {
		return err
	}
	known, err := ownPane(d, pane)
	if err != nil {
		return err
	}
	if known {
		if _, err := deps.provider(c).Stop(ctx, runtime.Target{Pane: pane}); err != nil {
			return err
		}
		if pane, err = labelledPane(ctx, c, d.Workspace, d.Label); err != nil || pane == "" {
			return err
		}
	}
	return notOwnPane(d, pane)
}

// ownPane reports whether a record of the route is of the pane.
func ownPane(d stepData, pane string) (bool, error) {
	known, _, err := openedAs(d, paneRecord(d, pane))
	if err == nil && !known {
		known, _, err = openedAs(d, olderPaneRecord(d))
	}
	return known, err
}

func notOwnPane(d stepData, pane string) error {
	return fmt.Errorf("the %s has to start again in a new pane, but the pane %s with its label is not one that this route opened; close it with herdr pane close %s and run up again", d.Label, pane, pane)
}

// targetMoved reports whether the checkpointer was started on another pane than
// its agent has now. The record of an earlier version names no pane, and that
// version kept no record of the panes it opened: an agent's pane that has one
// was made later, so the checkpointer works on another and only a person can
// say whose its pane is.
func targetMoved(ctx context.Context, c *herdr.Client, d stepData) (bool, error) {
	if d.Label != labelCheckpoint {
		return false, nil
	}
	target, err := os.ReadFile(serviceStamp(d))
	if err != nil {
		return false, err
	}
	record, err := c.AgentGet(ctx, d.Name)
	if err != nil {
		return false, fmt.Errorf("agent %s: %w", d.Name, err)
	}
	if len(target) > 0 {
		return record.PaneID != string(target), nil
	}
	if !exists(paneRecord(d, record.PaneID)) {
		return false, nil
	}
	pane, err := labelledPane(ctx, c, d.Workspace, d.Label)
	if err != nil || pane == "" {
		return true, err
	}
	return false, fmt.Errorf("the %s was started before %s got its pane %s, and nothing says which pane it works on; close it with herdr pane close %s and run up again", d.Label, d.Name, record.PaneID, pane)
}

func probeService(ctx context.Context, deps Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	v, _, err := probePane(ctx, deps, c, d)
	switch {
	case exists(serviceStamp(d)):
		if err == nil && v == ops.Matches {
			var moved bool
			if moved, err = targetMoved(ctx, c, d); err == nil && !moved {
				return ops.Matches, "", nil
			}
		}
		// The step can run again as it is: it looks at the same things first
		// and says what is wrong.
		return ops.Absent, "", nil
	case err != nil:
		return ops.Unknown, "", err
	case v == ops.Absent:
		return ops.Absent, "", nil
	}
	if exists(reopenRecord(d)) {
		// A pane that is not the route's was refused before anything was sent.
		pane, err := labelledPane(ctx, c, d.Workspace, d.Label)
		if err != nil {
			return ops.Unknown, "", err
		}
		if known, err := ownPane(d, pane); err == nil && !known {
			return ops.Absent, "", nil
		}
	}
	return ops.Unknown, "the " + d.Label + " pane exists but its start is not recorded", nil
}
