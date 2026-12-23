package launch

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	startSuffix = ".start"
	rcSuffix    = ".rc"
	// cmdSuffix names the file that says which command a step's markers are of.
	cmdSuffix = ".cmd"
	// maxRCSize is the length of the largest exit status, 255.
	maxRCSize = 3
)

// MarkerState is what the marker files prove about a step.
type MarkerState string

const (
	// MarkerNotStarted means no .start file: the shell writes that file before
	// the command, so the command never ran.
	MarkerNotStarted MarkerState = "not-started"
	// MarkerUncertain means a .start file with no status: the effect may have
	// happened. An empty .rc is this state too, since the shell creates the
	// file before it writes the status.
	MarkerUncertain MarkerState = "uncertain"
	// MarkerFinished means the command ended and .rc holds its status.
	MarkerFinished MarkerState = "finished"
)

// Marker is the state of one step's markers.
type Marker struct {
	State MarkerState
	// RC is the exit status when State is MarkerFinished.
	RC int
}

// ReadMarker reads the markers of step n. Files that the wrapper cannot have
// produced are an error, never a guess.
func ReadMarker(stepsDir string, n int) (Marker, error) {
	if err := checkStepNumber(n); err != nil {
		return Marker{}, err
	}
	return readMarker(stepsDir, strconv.Itoa(n))
}

// ReadStepMarker reads the markers of step n as those of step run at the place.
// A later start of a route can have another command under the same number, or
// the same one in another place: that never ran, whatever the markers of the
// earlier one say. What is known of the command from another number, or from
// before another one replaced it, counts when it must not be repeated: when it
// was interrupted, and for a once step always. Markers that name no command, as
// earlier versions left them, are the step's own; see NameMarkers.
func ReadStepMarker(stepsDir string, n int, at Place, step Step) (Marker, error) {
	if err := checkStepNumber(n); err != nil {
		return Marker{}, err
	}
	id := commandID(at, step.Command)
	ran, err := markedCommand(stepsDir, n)
	if err != nil {
		return Marker{}, err
	}
	if ran == "" || ran == id {
		marker, err := ReadMarker(stepsDir, n)
		if err != nil || marker.State != MarkerNotStarted {
			return marker, err
		}
	}
	found := Marker{State: MarkerNotStarted}
	kept, err := earlierRuns(stepsDir, n, id)
	if err != nil {
		return Marker{}, err
	}
	for _, name := range kept {
		marker, err := readMarker(stepsDir, name)
		if err != nil {
			return Marker{}, err
		}
		switch {
		case marker.State == MarkerFinished && marker.RC == 0 && step.Once:
			return marker, nil
		case marker.State == MarkerUncertain,
			marker.State == MarkerFinished && step.Once && found.State == MarkerNotStarted:
			found = marker
		}
	}
	return found, nil
}

// PrepareStep makes step n ready to run: it forgets the step's earlier runs and
// then records the command the next markers will be of.
func PrepareStep(stepsDir string, n int, at Place, step Step) error {
	if err := ForgetStep(stepsDir, n, at, step); err != nil {
		return err
	}
	return nameMarkers(stepsDir, n, commandID(at, step.Command))
}

// ForgetStep removes what is known of step's runs, because it is to run again:
// its markers under n, those put aside, and an interrupted run under another
// number. A run that ended under another number is that step's. The markers of
// another command under n are put aside.
func ForgetStep(stepsDir string, n int, at Place, step Step) error {
	if err := checkStepNumber(n); err != nil {
		return err
	}
	id := commandID(at, step.Command)
	ran, err := markedCommand(stepsDir, n)
	if err != nil {
		return err
	}
	if ran != "" && ran != id {
		// The start goes first: a crash between the two leaves a run whose end
		// is unknown, and never one that did not happen.
		for _, suffix := range []string{startSuffix, rcSuffix} {
			from := filepath.Join(stepsDir, strconv.Itoa(n)+suffix)
			err := os.Rename(from, filepath.Join(stepsDir, strconv.Itoa(n)+"."+ran+suffix))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("keep marker: %w", err)
			}
		}
	}
	if err := ClearMarkers(stepsDir, n); err != nil {
		return err
	}
	kept, err := earlierRuns(stepsDir, n, id)
	if err != nil {
		return err
	}
	for _, name := range kept {
		marker, err := readMarker(stepsDir, name)
		if err != nil {
			return err
		}
		if marker.State == MarkerUncertain || strings.Contains(name, ".") {
			if err := clearMarkers(stepsDir, name); err != nil {
				return err
			}
		}
	}
	return nil
}

// NameMarkers records that step ran under n, for markers that an earlier version
// left without a command.
func NameMarkers(stepsDir string, n int, at Place, step Step) error {
	marker, err := ReadMarker(stepsDir, n)
	if err != nil || marker.State == MarkerNotStarted {
		return err
	}
	if ran, err := markedCommand(stepsDir, n); err != nil || ran != "" {
		return err
	}
	return nameMarkers(stepsDir, n, commandID(at, step.Command))
}

func nameMarkers(stepsDir string, n int, id string) error {
	path := filepath.Join(stepsDir, strconv.Itoa(n)+cmdSuffix)
	if _, err := statMarker(path); err != nil {
		return err
	}
	if err := os.WriteFile(path, []byte(id), 0o600); err != nil {
		return fmt.Errorf("record the command of step %d: %w", n, err)
	}
	return nil
}

// markedCommand is the command that step n's markers are of, empty when none is
// recorded.
func markedCommand(stepsDir string, n int) (string, error) {
	path := filepath.Join(stepsDir, strconv.Itoa(n)+cmdSuffix)
	info, err := statMarker(path)
	if err != nil || info == nil {
		return "", err
	}
	ran, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read marker: %w", err)
	}
	if b, err := hex.DecodeString(string(ran)); err != nil || len(b) != sha256.Size {
		return "", fmt.Errorf("marker %s names no command", path)
	}
	return string(ran), nil
}

// earlierRuns names the markers of a command's runs outside step n: those under
// another number and those put aside when another command took a number.
func earlierRuns(stepsDir string, n int, id string) ([]string, error) {
	entries, err := os.ReadDir(stepsDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read markers: %w", err)
	}
	var names []string
	for _, entry := range entries {
		if name, ok := strings.CutSuffix(entry.Name(), "."+id+startSuffix); ok {
			names = append(names, name+"."+id)
			continue
		}
		name, ok := strings.CutSuffix(entry.Name(), cmdSuffix)
		if !ok || name == strconv.Itoa(n) {
			continue
		}
		other, err := strconv.Atoi(name)
		if err != nil || checkStepNumber(other) != nil {
			continue
		}
		ran, err := markedCommand(stepsDir, other)
		if err != nil {
			return nil, err
		}
		if ran == id {
			names = append(names, name)
		}
	}
	return names, nil
}

// Place is where a prelude command runs: its folder, and the environment the
// launch gives it.
type Place struct {
	Cwd string
	Env map[string]string
}

// commandID is a checksum, so that the file holds none of the command's words.
// It is the same for a command that the configuration and a launch line spell
// differently. Herdsman's own variables are left out: they say which route and
// agent this is, and a later version may add one.
func commandID(at Place, c Command) string {
	env := map[string]string{}
	for name, value := range at.Env {
		if !strings.HasPrefix(name, "HERDSMAN_") {
			env[name] = value
		}
	}
	for _, v := range c.Env {
		env[v.Name] = v.Value
	}
	b, err := json.Marshal(struct {
		Cwd  string
		Env  map[string]string
		Argv []string
	}{filepath.Clean(at.Cwd), env, c.Argv})
	if err != nil {
		panic(err) // the struct holds only strings
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// ReadProbeMarker reads the markers of step n's probe.
func ReadProbeMarker(stepsDir string, n int) (Marker, error) {
	if err := checkStepNumber(n); err != nil {
		return Marker{}, err
	}
	return readMarker(stepsDir, probeID(n))
}

func readMarker(stepsDir, id string) (Marker, error) {
	startPath := filepath.Join(stepsDir, id+startSuffix)
	rcPath := filepath.Join(stepsDir, id+rcSuffix)
	startInfo, err := statMarker(startPath)
	if err != nil {
		return Marker{}, err
	}
	rcInfo, err := statMarker(rcPath)
	if err != nil {
		return Marker{}, err
	}
	switch {
	case rcInfo != nil && startInfo == nil:
		return Marker{}, fmt.Errorf("marker %s exists without its .start file", rcPath)
	case startInfo == nil:
		return Marker{State: MarkerNotStarted}, nil
	case rcInfo == nil || rcInfo.Size() == 0:
		return Marker{State: MarkerUncertain}, nil
	case rcInfo.Size() > maxRCSize:
		return Marker{}, fmt.Errorf("marker %s is too long for an exit status", rcPath)
	}
	data, err := os.ReadFile(rcPath)
	if err != nil {
		return Marker{}, fmt.Errorf("read marker: %w", err)
	}
	rc, err := parseRC(string(data))
	if err != nil {
		return Marker{}, fmt.Errorf("marker %s: %w", rcPath, err)
	}
	return Marker{State: MarkerFinished, RC: rc}, nil
}

// statMarker returns nil for a missing file. It never follows a link, and it
// refuses anything but a regular file, so opening a planted FIFO cannot block.
func statMarker(path string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("check marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("marker %s is not a regular file", path)
	}
	return info, nil
}

func parseRC(text string) (int, error) {
	rc, err := strconv.Atoi(text)
	if err != nil || rc < 0 || rc > 255 || strconv.Itoa(rc) != text {
		return 0, fmt.Errorf("%q is not an exit status", text)
	}
	return rc, nil
}

// ClearMarkers removes step n's markers and its probe's. Call it only on
// ActionRun, when the step is about to run again; a stale .rc would otherwise
// read as this run's status. On ActionProbe use ClearProbeMarkers, since this
// function removes the .start that is the only evidence the step may have run.
// Each .rc goes before its .start, so a crash here leaves the uncertain state
// and never a status without a start.
func ClearMarkers(stepsDir string, n int) error {
	if err := checkStepNumber(n); err != nil {
		return err
	}
	return clearMarkers(stepsDir, strconv.Itoa(n), probeID(n))
}

// ClearProbeMarkers removes only the old result of step n's probe, before the
// probe runs again. The step's own markers stay, so a crash after this call
// still reads as uncertain and can never run a never or once step twice.
func ClearProbeMarkers(stepsDir string, n int) error {
	if err := checkStepNumber(n); err != nil {
		return err
	}
	return clearMarkers(stepsDir, probeID(n))
}

func clearMarkers(stepsDir string, ids ...string) error {
	for _, id := range ids {
		for _, suffix := range []string{rcSuffix, startSuffix} {
			err := os.Remove(filepath.Join(stepsDir, id+suffix))
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("clear marker: %w", err)
			}
		}
	}
	return nil
}
