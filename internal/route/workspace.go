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
	"strings"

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
	return errors.Join(writeFileNew(paneRecord(d, pane), []byte(opening(d))), writeFileNew(openedRecord(d), []byte(pane)))
}

// openedRecord names the pane that the start opened last for the step's label.
func openedRecord(d stepData) string {
	return stepRecord(d, "pane-for-"+d.Label)
}

// openedFor is that pane, or empty when there is none.
func openedFor(d stepData) (string, error) {
	pane, err := os.ReadFile(openedRecord(d))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(pane), err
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
	own, err := openedFor(d)
	if err != nil {
		return "", err
	}
	// An earlier version did not say which pane it opened for what.
	known := own != "" || exists(reopenRecord(d))
	var unlabeled, sibling string
	for _, p := range snapshot.Panes {
		if p.WorkspaceID != workspace {
			continue
		}
		switch label := labelOf(p); {
		case label == d.Label && known && p.ID != own:
			return "", fmt.Errorf("the %s has to start again in a new pane, but the pane %s has its label and is not one that this route opened for it; give that pane another label with herdr pane rename %s <label> and run up again", d.Label, p.ID, p.ID)
		case label == d.Label:
			return p.ID, checkOpening(d, p.ID)
		case label == "" && known && p.ID != own:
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

// serviceStamp is the record of a started service: the pane that got its line,
// and for the checkpointer the pane it works on. The record of an earlier version
// is empty.
func serviceStamp(d stepData) string {
	return stepRecord(d, "service-"+d.Label)
}

// reopenRecord is there once the service's pane is given up for another one. The
// next pane is one that the route opens for it, also after a crash: a label does
// not say whose a pane is, since a person can give it to any.
func reopenRecord(d stepData) string {
	return stepRecord(d, "reopen-"+d.Label)
}

// applyService starts a service in its pane, once for each pane it gets. The
// record outlives the pane when a person closes it, and goes before a new one is
// made. A checkpointer whose agent has another pane now is closed first.
func applyService(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	if exists(serviceStamp(d)) {
		ok, pane, err := serving(ctx, c, d)
		var which *whichPaneError
		if errors.As(err, &which) {
			return errors.Join(err, writeFileNew(reopenRecord(d), nil))
		}
		if err != nil || ok {
			return err
		}
		own, err := openedFor(d)
		if err != nil {
			return err
		}
		asked := exists(reopenRecord(d))
		if err := writeFileNew(reopenRecord(d), nil); err != nil {
			return err
		}
		if pane != "" && pane != own && !asked {
			// Its label brought it the line: it is another service's or a person's.
			return fmt.Errorf("the %s has to start again, and runs in the pane %s, which this route did not open for it and does not close; look there, end the %s if it runs, and run up again", d.Label, pane, d.Label)
		}
		if pane != "" && pane == own {
			if _, err := deps.provider(c).Stop(ctx, runtime.Target{Pane: pane}); err != nil {
				return err
			}
		}
		if err := removeFile(serviceStamp(d)); err != nil {
			return err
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
	pane, err := ensurePane(ctx, deps, c, d)
	if err != nil {
		return err
	}
	if err := sendLine(ctx, c, pane, line); err != nil {
		return err
	}
	return writeFileNew(serviceStamp(d), []byte(pane+"\n"+target))
}

// serving reports whether a started service still runs as the step needs it. If
// not, it names the pane that is open and has to go.
func serving(ctx context.Context, c *herdr.Client, d stepData) (ok bool, pane string, err error) {
	record, err := os.ReadFile(serviceStamp(d))
	if err != nil {
		return false, "", err
	}
	pane, target, _ := strings.Cut(string(record), "\n")
	if pane == "" {
		ok, err = servingEarlier(ctx, c, d)
		return ok, "", err
	}
	if _, open, err := paneLabel(ctx, c, pane); err != nil || !open {
		return false, "", err
	}
	if d.Label != labelCheckpoint {
		return true, pane, nil
	}
	agent, err := c.AgentGet(ctx, d.Name)
	if err != nil {
		return false, "", fmt.Errorf("agent %s: %w", d.Name, err)
	}
	return agent.PaneID == target, pane, nil
}

// whichPaneError asks a person to close the pane of a checkpointer that an
// earlier version started.
type whichPaneError struct{ message string }

func (e *whichPaneError) Error() string { return e.message }

// servingEarlier is serving for a record of an earlier version, which names no
// pane. That version kept no record of the panes it opened either: an agent's
// pane that has one was made later, so the checkpointer works on another. Without
// a pane of its label the service counts as running all the same, since a person
// can have renamed that, unless it is a checkpointer with nothing to work on.
func servingEarlier(ctx context.Context, c *herdr.Client, d stepData) (bool, error) {
	pane, err := labelledPane(ctx, c, d.Workspace, d.Label)
	if err != nil {
		return false, err
	}
	if d.Label != labelCheckpoint {
		return true, nil
	}
	agent, err := c.AgentGet(ctx, d.Name)
	if err != nil {
		return false, fmt.Errorf("agent %s: %w", d.Name, err)
	}
	if !exists(paneRecord(d, agent.PaneID)) {
		return true, nil
	}
	if pane == "" {
		return false, nil
	}
	return false, &whichPaneError{fmt.Sprintf("the %s was started before %s got its pane %s, and nothing says which pane it works on; close it with herdr pane close %s and run up again", d.Label, d.Name, agent.PaneID, pane)}
}

// paneLabel looks a pane up by its id.
func paneLabel(ctx context.Context, c *herdr.Client, pane string) (label string, open bool, err error) {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	for _, p := range snapshot.Panes {
		if p.ID == pane {
			return labelOf(p), true, nil
		}
	}
	return "", false, nil
}

func probeService(ctx context.Context, deps Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	unknown := "the " + d.Label + " pane exists but its start is not recorded"
	if exists(serviceStamp(d)) {
		if ok, _, err := serving(ctx, c, d); err == nil && ok {
			return ops.Matches, "", nil
		}
		// The step can run again as it is: it looks at the same things first
		// and says what is wrong.
		return ops.Absent, "", nil
	}
	if exists(reopenRecord(d)) {
		pane, err := openedFor(d)
		if err != nil {
			return ops.Unknown, "", err
		}
		// The line goes out only after the pane has a label.
		label, open, err := paneLabel(ctx, c, pane)
		switch {
		case err != nil:
			return ops.Unknown, "", err
		case open && label != "":
			return ops.Unknown, unknown, nil
		}
		return ops.Absent, "", nil
	}
	v, _, err := probePane(ctx, deps, c, d)
	switch {
	case err != nil:
		return ops.Unknown, "", err
	case v == ops.Absent:
		return ops.Absent, "", nil
	}
	return ops.Unknown, unknown, nil
}
