package route

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/runtime/legacytui"
)

// CheckResume refuses to start the agents of a stopped route on the Herdr TUI again when a
// file or folder they need is not at its recorded path, or when one of them still runs in
// another workspace. It changes nothing. A refusal there leaves no failed resume on record,
// whose advice, to stop the route first, cannot help with either. failed says that a resume failed
// since the last stop.
func CheckResume(ctx context.Context, start *ops.Operation, failed bool) error {
	if BackendOf(start) == runtime.BackendCore {
		return nil
	}
	var first stepData
	var agents []string
	for _, st := range start.Steps {
		if st.Effect != effectAgent {
			continue
		}
		d, err := decode(st)
		if err != nil {
			return fmt.Errorf("step %d of operation %s: %w", st.Ordinal, start.ID, err)
		}
		if err := inPlace(d); err != nil {
			return err
		}
		if agents = append(agents, d.Name); len(agents) == 1 {
			first = d
		}
	}
	if len(agents) == 0 {
		return nil
	}
	rt, err := (Deps{}).open(first)
	if err != nil {
		return err
	}
	snapshot, err := legacytui.ClientOf(rt).Snapshot(ctx)
	if err != nil {
		return nil //nolint:nilerr // The step that asks Herdr first says so, and changes nothing.
	}
	return noneElsewhere(snapshot, first, agents, failed)
}

// inPlace looks for what a new agent of the route needs. A record that is written to a route
// folder that is gone would make an empty one in its place.
func inPlace(d stepData) error {
	needs := []struct {
		what, path string
		dir        bool
	}{
		{"route file", filepath.Join(d.Folder, RouteFile), false},
		{"inbox", d.Inbox, true},
		{"folder that an agent opens in", d.paneFolder(), true},
	}
	for _, n := range needs {
		if n.path == "" {
			continue
		}
		info, err := os.Stat(n.path)
		if err == nil && info.IsDir() != n.dir {
			err = &fs.PathError{Op: "stat", Path: n.path, Err: fs.ErrInvalid}
		}
		if err != nil {
			return fmt.Errorf("the route cannot go on without its %s: %w; put it back, then resume again", n.what, err)
		}
	}
	return nil
}

// noneElsewhere refuses when one of the route's agents runs outside its workspace: a start would
// adopt that agent where it is, and no stop looks there. A stop of a stopped route does something
// only after a resume that failed.
func noneElsewhere(snapshot herdr.Snapshot, d stepData, agents []string, failed bool) error {
	within := workspaceID(snapshot, d.Workspace)
	for _, a := range snapshot.Agents {
		if a.Name == nil || !slices.Contains(agents, *a.Name) || within != "" && a.WorkspaceID == within {
			continue
		}
		back := ""
		if within == "" {
			again := "resume again"
			if failed {
				again = "run: herdsman stop " + d.Route + ", then resume again"
			}
			back = fmt.Sprintf("If that workspace only has another name now, name it back with: %s, then %s. If not, ", herdrCommand(d, "workspace rename "+shellQuote(a.WorkspaceID)+" "+shellQuote(d.Workspace)), again)
		}
		return fmt.Errorf("%s still runs in the pane %s, which is not in the route's workspace %s. %slook at the pane, and close it with: %s, then resume again",
			*a.Name, a.PaneID, d.Workspace, back, herdrCommand(d, "pane close "+shellQuote(a.PaneID)))
	}
	return nil
}

// herdrCommand is a command for a shell that goes to the route's Herdr, whichever one the person
// who runs it has open.
func herdrCommand(d stepData, command string) string {
	if d.Socket == "" {
		return "herdr " + command
	}
	return "HERDR_SOCKET_PATH=" + shellQuote(d.Socket) + " herdr " + command
}

// noPane stands in the record of a label whose pane ended, with a stop or while the route ran.
// It is no pane's id, so neither another pane with the label nor one that has the old id now
// counts as the route's.
const noPane = "none: stopped"

// releasedRecord names the resume that has put the pane records of a stopped route in order.
func releasedRecord(d stepData) string { return stepRecord(d, "released") }

func released(d stepData) (bool, error) {
	by, err := os.ReadFile(releasedRecord(d))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil && string(by) == d.Op, err
}

// releasePanes forgets the panes of a stopped route and its services. A pane that is open in
// the route's workspace and has its label stays: a resume that failed after the stop opened it.
// With another terminal only its id stays, so that a stop can still close it: whatever ran in
// it has ended.
func releasePanes(snapshot herdr.Snapshot, d stepData) error {
	// The folder can have gone while Herdr and the keychain answered.
	if err := inPlace(d); err != nil {
		return err
	}
	if err := makeSteps(d); err != nil {
		return err
	}
	open := map[string]herdr.Pane{}
	if within := workspaceID(snapshot, d.Workspace); within != "" {
		for _, p := range snapshot.Panes {
			if p.WorkspaceID == within {
				open[p.ID] = p
			}
		}
	}
	for _, labels := range groupLabels {
		for _, d.Label = range labels {
			own, err := openedFor(d)
			if err != nil {
				return err
			}
			if p, ok := open[own]; ok && labelOf(p) == d.Label {
				if same, err := sameTerminal(d, p); err != nil {
					return err
				} else if same {
					continue
				}
			} else if err := replaceFile(openedRecord(d), []byte(noPane)); err != nil {
				return err
			}
			for _, record := range []string{serviceStamp(d), reopenRecord(d)} {
				if err := removeFile(record); err != nil {
					return err
				}
			}
		}
	}
	return replaceFile(releasedRecord(d), []byte(d.Op))
}

// makeSteps makes the folders for the records of a start. It makes no route folder: when that is
// gone, an empty one in its place would look like the route.
func makeSteps(d stepData) error {
	for _, dir := range []string{filepath.Join(d.Folder, ".steps"), filepath.Dir(stepRecord(d, "x"))} {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
	}
	return nil
}

// replaceFile writes a file in one move, so that a failed write leaves the earlier one.
func replaceFile(path string, data []byte) error {
	if err := os.WriteFile(path+".tmp", data, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
