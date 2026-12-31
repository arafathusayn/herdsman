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
)

func workspaceID(snapshot herdr.Snapshot, label string) string {
	for _, w := range snapshot.Workspaces {
		if w.Label == label {
			return w.ID
		}
	}
	return ""
}

// applyWorkspace makes the workspace if it is absent. For a resume it first puts the records of
// the route's panes in order, after everything that can refuse. The step then has the label of
// the first agent, which takes the workspace's first pane.
func applyWorkspace(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	resumes := d.Control != nil
	if resumes {
		if err := inPlace(d); err != nil {
			return err
		}
	}
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return err
	}
	there := workspaceID(snapshot, d.Workspace) != ""
	if there && !resumes {
		return nil
	}
	if resumes {
		if err := noneElsewhere(snapshot, d, d.Control.Agents, true); err != nil {
			return err
		}
	}
	env, err := paneEnv(deps, d)
	if err != nil {
		return err
	}
	if resumes {
		if err := releasePanes(snapshot, d); err != nil {
			return err
		}
	}
	if there {
		return nil
	}
	var r struct {
		RootPane openedPane `json:"root_pane"`
	}
	params := map[string]any{"label": d.Workspace, "cwd": d.paneFolder(), "focus": false, "env": env}
	if err := c.Call(ctx, "workspace.create", params, &r); err != nil {
		return err
	}
	if r.RootPane.PaneID == "" {
		return errors.New("herdr answered without a pane id")
	}
	return recordPane(d, r.RootPane)
}

func probeWorkspace(ctx context.Context, _ Deps, c *herdr.Client, d stepData) (ops.Verdict, string, error) {
	if d.Control != nil {
		// A workspace of that name can be there although the step refused, or
		// ended before the old records were gone.
		if err := inPlace(d); err != nil {
			return ops.Absent, err.Error(), nil
		}
		if ok, err := released(d); err != nil || !ok {
			return ops.Absent, "", err
		}
	}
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

// openedPane is what Herdr answers about a pane that it opened.
type openedPane struct {
	PaneID     string `json:"pane_id"`
	TerminalID string `json:"terminal_id"`
}

// terminalRecord is the file with the terminal of one pane. After a restart Herdr brings every
// pane back with the same id, label and name of its workspace, and starts agents again whose
// session it knows. The terminal is a new one, and the environment that the pane was opened with
// is lost. So another terminal says that a pane is not usable as it was opened: it is a restored
// one, or a person's on another server. It does not say whose it is. A stop and a pause go by id
// and label, because a restored agent that they leave alone would run on.
func terminalRecord(d stepData, pane string) string {
	return filepath.Join(d.Folder, ".steps", "pane-terminal-"+url.PathEscape(pane))
}

// sameTerminal says whether the pane is still the one that was opened. An earlier version kept
// no terminal, and then the id has to do.
func sameTerminal(d stepData, p herdr.Pane) (bool, error) {
	opened, err := recordedTerminal(d, p.ID)
	return err == nil && (opened == "" || opened == p.TerminalID), err
}

// recordedTerminal is the terminal on record of a pane, or empty.
func recordedTerminal(d stepData, pane string) (string, error) {
	terminal, err := os.ReadFile(terminalRecord(d, pane))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(terminal), err
}

// afterPause says that the step starts a service again after a pause. People pause a route to go
// on later, so it takes a restored pane as it is.
func (d stepData) afterPause() bool { return d.Control != nil && d.Control.Paused }

// errRestored refuses a pane that has the label and the id on record, and another terminal.
func errRestored(d stepData, pane string) error {
	again := "Look at the pane, close it with: " + herdrCommand(d, "pane close "+shellQuote(pane)) + ", then run the same command again"
	if d.Control != nil {
		again = "Look at the pane. If nothing in it is needed, run: herdsman stop " + d.Route + ", which closes it, then resume again"
	}
	return fmt.Errorf("the pane %s has the label %s and the id that this route has on record, but another terminal. After a restart of Herdr that is so, and the pane has lost its environment; or it is not the route's. %s", pane, d.Label, again)
}

// recordPane writes how the pane was opened. It comes before the pane gets its
// label, so a crash leaves either a record or a pane that no step takes. The terminal comes
// first: a checksum without one is of an earlier version. The id comes last, and each in one
// move: an empty id would make any pane with the label the route's.
func recordPane(d stepData, p openedPane) error {
	if err := makeSteps(d); err != nil {
		return err
	}
	terminal := terminalRecord(d, p.PaneID)
	if p.TerminalID == "" {
		if err := removeFile(terminal); err != nil {
			return err
		}
	} else if err := replaceFile(terminal, []byte(p.TerminalID)); err != nil {
		return err
	}
	if err := replaceFile(paneRecord(d, p.PaneID), []byte(opening(d))); err != nil {
		return err
	}
	return replaceFile(openedRecord(d), []byte(p.PaneID))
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

// openedForOther says whether the start opened the pane for another label, which
// a person can have cleared since.
func openedForOther(d stepData, pane string) (bool, error) {
	for _, labels := range groupLabels {
		for _, label := range labels {
			other := d
			other.Label = label
			if own, err := openedFor(other); err != nil || label != d.Label && own == pane {
				return err == nil, err
			}
		}
	}
	return false, nil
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
	var pane openedPane
	var sibling string
	for _, p := range snapshot.Panes {
		if p.WorkspaceID != workspace {
			continue
		}
		switch label := labelOf(p); {
		case label == d.Label && known && p.ID != own:
			return "", fmt.Errorf("the %s has to start again in a new pane, but the pane %s has its label and is not one that this route opened for it; give that pane another label with herdr pane rename %s <label>, or close it if nothing in it is needed, and run up again", d.Label, p.ID, p.ID)
		case label == d.Label:
			same, err := sameTerminal(d, p)
			if err != nil {
				return "", err
			}
			if !same && !d.afterPause() {
				return "", errRestored(d, p.ID)
			}
			return p.ID, checkOpening(d, p.ID)
		case label == "" && known && p.ID != own:
		case label == "":
			_, same, err := openedAs(d, paneRecord(d, p.ID))
			if err != nil {
				return "", err
			}
			taken, err := openedForOther(d, p.ID)
			if err != nil {
				return "", err
			}
			alive, err := sameTerminal(d, p)
			if err != nil {
				return "", err
			}
			if same && !taken && alive && pane.PaneID == "" {
				pane = openedPane{p.ID, p.TerminalID}
			}
		case inGroup(d.Group, label):
			sibling = p.ID
		}
	}
	var env map[string]string
	if pane.PaneID == "" {
		if env, err = paneEnv(deps, d); err != nil {
			return "", err
		}
	}
	switch {
	case pane.PaneID != "":
	case sibling != "":
		var r struct {
			Pane openedPane `json:"pane"`
		}
		params := map[string]any{"target_pane_id": sibling, "direction": "right", "cwd": d.paneFolder(), "focus": false, "env": env}
		if err := c.Call(ctx, "pane.split", params, &r); err != nil {
			return "", err
		}
		pane = r.Pane
	default:
		var r struct {
			RootPane openedPane `json:"root_pane"`
		}
		params := map[string]any{"workspace_id": workspace, "cwd": d.paneFolder(), "label": d.Group, "focus": false, "env": env}
		if err := c.Call(ctx, "tab.create", params, &r); err != nil {
			return "", err
		}
		pane = r.RootPane
	}
	if pane.PaneID == "" {
		return "", errors.New("herdr answered without a pane id")
	}
	if err := recordPane(d, pane); err != nil {
		return "", err
	}
	if err := c.Call(ctx, "pane.rename", map[string]any{"pane_id": pane.PaneID, "label": d.Label}, nil); err != nil {
		return "", err
	}
	return pane.PaneID, nil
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
// the pane that a checkpointer works on, and the first one's terminal. The record
// of an earlier version is empty.
func serviceStamp(d stepData) string {
	return stepRecord(d, "service-"+d.Label)
}

// reopenRecord is there from when a service has to start again until it has. Only
// a pane that the route opens for it since then is its pane: a label does not say
// whose a pane is, since a person can give it to any.
func reopenRecord(d stepData) string {
	return stepRecord(d, "reopen-"+d.Label)
}

// applyService starts a service in its pane, once for each pane it gets. When a
// checkpointer's agent has another pane now, a person is asked to close the
// checkpointer's: something else can run there, so no pane is ever closed here.
func applyService(ctx context.Context, deps Deps, c *herdr.Client, d stepData) error {
	if exists(serviceStamp(d)) {
		ok, ask, err := serving(ctx, c, d)
		if err != nil || ok {
			return err
		}
		if ask == "" {
			// Before the id goes: a stop closes this pane by it.
			if err := refuseRestored(ctx, c, d); err != nil {
				return err
			}
		}
		if err := writeFileNew(reopenRecord(d), nil); err != nil {
			return err
		}
		if ask != "" {
			return errors.New(ask)
		}
		if err := makeSteps(d); err != nil {
			return err
		}
		// Not an empty record: with that a stop would take any pane with the label.
		if err := replaceFile(openedRecord(d), []byte(noPane)); err != nil {
			return err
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
	open, err := openPane(ctx, c, pane, "")
	if err != nil {
		return err
	}
	if open == nil {
		return fmt.Errorf("the pane %s of the %s is gone", pane, d.Label)
	}
	if err := sendLine(ctx, c, pane, line); err != nil {
		return err
	}
	if err := writeFileNew(serviceStamp(d), []byte(pane+"\n"+target+"\n"+open.TerminalID)); err != nil {
		return err
	}
	return removeFile(reopenRecord(d))
}

// serving reports whether a started service still runs as the step needs it. If
// it has to start again although its pane is open, ask says what a person has to
// do first.
func serving(ctx context.Context, c *herdr.Client, d stepData) (ok bool, ask string, err error) {
	record, err := os.ReadFile(serviceStamp(d))
	if err != nil {
		return false, "", err
	}
	fields := append(strings.Split(string(record), "\n"), "", "")
	pane, target := fields[0], fields[1]
	if pane == "" {
		return servingEarlier(ctx, c, d)
	}
	open, err := openPane(ctx, c, pane, fields[2])
	if err != nil || open == nil {
		return false, "", err
	}
	if d.Label != labelCheckpoint {
		return true, "", nil
	}
	agent, err := c.AgentGet(ctx, d.Name)
	if err != nil {
		return false, "", fmt.Errorf("agent %s: %w", d.Name, err)
	}
	if agent.PaneID == target {
		return true, "", nil
	}
	if labelOf(*open) != d.Label && exists(reopenRecord(d)) {
		return false, "", nil // A person was asked, and kept the pane for something else.
	}
	return false, askToClose(d, open.ID, agent.PaneID), nil
}

func askToClose(d stepData, pane, now string) string {
	return fmt.Sprintf("%s has the new pane %s, and the %s in the pane %s does not work on that one; close it with herdr pane close %s, or give it another label if something else runs there, and run up again", d.Name, now, d.Label, pane, pane)
}

// refuseRestored refuses to start a service again whose pane is there, in the route's workspace,
// with its id and its label, as ensurePane finds it.
// The service is not in it any more, so the terminal is another one.
func refuseRestored(ctx context.Context, c *herdr.Client, d stepData) error {
	own, err := openedFor(d)
	if err != nil || own == "" || d.afterPause() {
		return err
	}
	open, err := labelledPane(ctx, c, d.Workspace, d.Label, own)
	if err != nil || open == "" {
		return err
	}
	return errRestored(d, own)
}

// servingEarlier is serving for a record of an earlier version, which names no
// pane. That version kept no record of the panes it opened either: an agent's
// pane that has one was made later, so the checkpointer works on another. Any
// other service counts as running, since a person can have renamed its pane.
func servingEarlier(ctx context.Context, c *herdr.Client, d stepData) (ok bool, ask string, err error) {
	if d.Label != labelCheckpoint {
		return true, "", nil
	}
	agent, err := c.AgentGet(ctx, d.Name)
	if err != nil {
		return false, "", fmt.Errorf("agent %s: %w", d.Name, err)
	}
	if !exists(paneRecord(d, agent.PaneID)) {
		return true, "", nil
	}
	pane, err := labelledPane(ctx, c, d.Workspace, d.Label, "")
	if err != nil || pane == "" {
		return false, "", err
	}
	return false, askToClose(d, pane, agent.PaneID), nil
}

// openPane looks a pane up by its terminal if that is given, and by its id if
// not: another Herdr server, or the same one later, can use the id again.
func openPane(ctx context.Context, c *herdr.Client, pane, terminal string) (*herdr.Pane, error) {
	snapshot, err := c.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range snapshot.Panes {
		if terminal != "" && p.TerminalID == terminal || terminal == "" && p.ID == pane {
			return &p, nil
		}
	}
	return nil, nil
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
	pane, err := openedFor(d)
	if err != nil {
		return ops.Unknown, "", err
	}
	if pane != "" || exists(reopenRecord(d)) {
		// The line goes out only to that pane, and after it has a label.
		terminal := ""
		if !d.afterPause() {
			if terminal, err = recordedTerminal(d, pane); err != nil {
				return ops.Unknown, "", err
			}
		}
		open, err := openPane(ctx, c, pane, terminal)
		switch {
		case err != nil:
			return ops.Unknown, "", err
		case open != nil && labelOf(*open) != "":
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
