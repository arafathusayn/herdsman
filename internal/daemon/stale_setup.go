package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// setupNote tells the person what the setup command leaves to them.
const setupNote = "choose and read the policy files that apply now; the setup approves the files you name"

// StaleSetup is a route whose setup proof is stale or missing: its inbox
// moves nothing until a person records the proof again.
//
// JSON fields: route, command, what the person runs, and note, what they do
// before that. A <file> in the command is a file the person chooses.
type StaleSetup struct {
	Route   string `json:"route"`
	Command string `json:"command"`
	Note    string `json:"note"`
}

func (s StaleSetup) String() string {
	return "route " + s.Route + ": setup proof stale or missing; its inbox stays stopped until a person runs: " + s.Command + " (" + s.Note + ")"
}

// StaleSetups lists the routes of a private home whose setup proof is stale
// or missing, by name. It reads the files itself and writes nothing, not even
// the stale latch, so it needs no daemon and does not wait for the daemon's
// next check. executable is the herdsman to judge by when no daemon runs.
func StaleSetups(privateHome, executable string) ([]StaleSetup, error) {
	return staleSetups(privateHome, executable, "")
}

// staleSetups is StaleSetups for a private home named by --private-home
// (option), which the commands then name too.
func staleSetups(privateHome, executable, option string) ([]StaleSetup, error) {
	rf, err := ReadRoutes(privateHome)
	if err != nil {
		return nil, err
	}
	d := &Daemon{cfg: Config{PrivateHome: privateHome, Executable: runningExecutable(privateHome, executable)}}
	stale := []StaleSetup{}
	for _, name := range slices.Sorted(maps.Keys(rf.Routes)) {
		r := &Route{d: d, name: name, inbox: rf.Routes[name].Inbox}
		// Without its inbox a route has nothing to set up.
		if exists(r.inbox) && !r.checkProof(false) {
			stale = append(stale, StaleSetup{Route: name, Command: r.setupCommand(option), Note: setupNote})
		}
	}
	return stale, nil
}

// runningExecutable is the executable of the daemon that runs on a private
// home, which a proof must name, or fallback when none runs there.
func runningExecutable(privateHome, fallback string) string {
	rec, ok := readDaemonIdentity(privateHome)
	if !ok {
		return fallback
	}
	p, err := procIdentity(rec.PID)
	if err != nil || p.Executable != rec.Executable || p.Start.UnixNano() != rec.StartNS {
		return fallback
	}
	return rec.Executable
}

// setupCommand is the setup that renews the route's proof. It names no file:
// what an old proof says is no reason to approve the same again. It asks for
// a boundary or a target file when the old proof or the inbox has one, and
// when that cannot be told, because a setup without the option drops it.
func (r *Route) setupCommand(option string) string {
	words := []string{"herdsman daemon"}
	if option != "" {
		words = append(words, "--private-home", shellWord(option))
	}
	words = append(words, "setup", r.name, "--rule <file>")
	doc, ok := r.readSetup()
	unreadable := !ok && mayExist(r.path("setup.json"))
	if !ok {
		doc = &SetupV2{Boundary: json.RawMessage("{}")}
	}
	var b struct {
		Courier []json.RawMessage `json:"courier_panes"`
		Lower   []json.RawMessage `json:"lower_trust"`
	}
	if unreadable || json.Unmarshal(doc.Boundary, &b) != nil || len(b.Courier)+len(b.Lower) > 0 {
		words = append(words, "--boundary <file>")
	}
	for i, raw := range []json.RawMessage{doc.WatchTargets, doc.ResumeTargets} {
		inProof := len(raw) > 0 && string(raw) != "null"
		if unreadable || inProof || mayExist(r.path(targetFiles[i])) {
			words = append(words, targetOption(targetFiles[i])+" <file>")
		}
	}
	return strings.Join(words, " ")
}

// targetOption is the option of setup that names a target file.
func targetOption(file string) string {
	return "--" + strings.TrimSuffix(file, filepath.Ext(file))
}

// mayExist reports whether something is at path, or that cannot be told.
func mayExist(path string) bool {
	_, err := os.Lstat(path)
	return !errors.Is(err, os.ErrNotExist)
}

// shellWord quotes text for a shell when it needs it.
func shellWord(text string) string {
	if strings.Trim(text, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789/._-+=:@%,") == "" && text != "" {
		return text
	}
	return quoteForShell(text)
}

// outWithStale prints the result of a command that started a daemon and the
// routes that wait for a person since then. They do not change the exit code.
func (a *AdminEnv) outWithStale(v map[string]any, text, privateHome, option string) {
	stale, err := staleSetups(privateHome, a.Executable, option)
	if err != nil {
		a.out(v, text)
		a.staleUnknown(err)
		return
	}
	v["stale_setups"] = stale
	a.out(v, text)
	if a.JSON {
		return
	}
	for _, s := range stale {
		fmt.Fprintln(a.Stdout, s)
	}
}

func (a *AdminEnv) staleUnknown(err error) {
	fmt.Fprintf(a.Stderr, "herdsman daemon: cannot tell which routes need a setup: %v\n", err)
}

// warnStale says on stderr which routes wait for a person, for a command that started a
// daemon and has a result of its own. With none it says nothing.
func (a *AdminEnv) warnStale(privateHome string) {
	stale, err := staleSetups(privateHome, a.Executable, "")
	if err != nil {
		a.staleUnknown(err)
		return
	}
	for _, s := range stale {
		fmt.Fprintln(a.Stderr, s)
	}
}
