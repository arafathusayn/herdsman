package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// newVersion changes the installed binary, as an upgrade does.
func newVersion(t *testing.T, h *harness) {
	t.Helper()
	if err := os.WriteFile(h.cfg.Executable, []byte("the next binary"), 0o700); err != nil {
		t.Fatal(err)
	}
}

// TestLifecycleCommandsNameStaleSetups: a daemon that starts as another
// version leaves every inbox stopped, and the command that started it says
// which routes wait for a person and what to run. The exit code stays 0.
func TestLifecycleCommandsNameStaleSetups(t *testing.T) {
	for _, command := range []string{"install", "start", "restart"} {
		t.Run(command, func(t *testing.T) {
			h, _, sup := newSup(t, "linux")
			run := func(args ...string) string {
				t.Helper()
				var out, errb bytes.Buffer
				a := &AdminEnv{Getenv: func(k string) string {
					if k == "HERDSMAN_PRIVATE_HOME" {
						return h.ph
					}
					return ""
				}, Stdout: &out, Stderr: &errb, Version: testVersion, Executable: h.cfg.Executable, Supervisor: sup}
				if code := RunDaemon(a, args); code != 0 || errb.Len() > 0 {
					t.Fatalf("%v: exit %d %q %q", args, code, out.String(), errb.String())
				}
				return out.String()
			}
			h.route("a")
			h.route("b")
			h.stop()
			run("install")
			if out := run(command); strings.Contains(out, "setup") {
				t.Fatalf("every proof is valid, and %s says %q", command, out)
			}
			newVersion(t, h)
			line := func(route string) string {
				return "route " + route + ": setup proof stale or missing; its inbox stays stopped until a person runs: herdsman daemon setup " + route + " --rule <file> (" + setupNote + ")\n"
			}
			out := run(command)
			if first, rest, _ := strings.Cut(out, "\n"); !strings.Contains(first, "ed herdsman "+testVersion) || rest != line("a")+line("b") {
				t.Fatalf("%s says %q", command, out)
			}
			h.setup("b")
			var got struct {
				Version string       `json:"version"`
				Stale   []StaleSetup `json:"stale_setups"`
			}
			out = run("--json", command)
			want := []StaleSetup{{Route: "a", Command: "herdsman daemon setup a --rule <file>", Note: setupNote}}
			if json.Unmarshal([]byte(out), &got) != nil || got.Version != testVersion || !reflect.DeepEqual(got.Stale, want) {
				t.Fatalf("%s --json says %q", command, out)
			}
			h.setup("a")
			if out := run("--json", command); !strings.Contains(out, `"stale_setups":[]`) {
				t.Fatalf("no route is stale, and %s --json says %q", command, out)
			}
		})
	}
}

// TestSetupAsksBeforeItRemovesATargetFile: a setup without the option of a
// target file that exists removes it only after a yes; without one nothing
// changes.
func TestSetupAsksBeforeItRemovesATargetFile(t *testing.T) {
	for _, name := range targetFiles {
		t.Run(name, func(t *testing.T) {
			h, _, sup := newSup(t, "linux")
			adminRun(h, sup, nil, nil, false, "route", "create", "--repo", "repo", "--route", "r")
			box := filepath.Join(h.ph, "repo-r")
			file, proof := filepath.Join(box, name), filepath.Join(box, "setup.json")
			if err := os.WriteFile(file, []byte("[]\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			setup := func(answers string) (string, string, int) {
				return adminRun(h, sup, strings.NewReader(answers), nil, true, "setup", "r", "--rule", h.rules)
			}
			yes := strings.Repeat("y\n", 6)
			for _, answers := range []string{yes + "n\n", yes} {
				out, errOut, code := setup(answers)
				if code != 2 || !strings.Contains(out, "Remove "+file+" (") || !strings.Contains(errOut, "nothing recorded") {
					t.Fatalf("%q: exit %d %q %q", answers, code, out, errOut)
				}
				if !exists(file) || exists(proof) {
					t.Fatalf("%q changed the inbox", answers)
				}
			}
			if out, errOut, code := setup(yes + "y\n"); code != 0 || exists(file) || !exists(proof) {
				t.Fatalf("after a yes: exit %d %q %q", code, out, errOut)
			}
			if out, _, code := setup(yes); code != 0 || strings.Contains(out, "Remove ") {
				t.Fatalf("with no target file: exit %d %q", code, out)
			}
		})
	}
}

// TestStaleSetupsWritesNothing: the look at the proofs finds a stale one
// without a daemon and leaves the latch to the daemon.
func TestStaleSetupsWritesNothing(t *testing.T) {
	h := newHarness(t)
	_, _, dir := h.route("a")
	h.stop()
	newVersion(t, h)
	stale, err := StaleSetups(h.ph, h.cfg.Executable)
	if err != nil || len(stale) != 1 || stale[0].Route != "a" {
		t.Fatalf("%v %v", stale, err)
	}
	if exists(filepath.Join(dir, "state", proofLatch)) {
		t.Fatal("the look wrote the stale latch")
	}
}

// TestStaleSetupJudgesByTheRunningDaemon: the proof must name the daemon's
// executable, which need not be the one that asks.
func TestStaleSetupJudgesByTheRunningDaemon(t *testing.T) {
	h := newHarness(t)
	if got := runningExecutable(h.ph, "/fallback"); got != "/fallback" {
		t.Fatalf("no daemon is recorded, and the executable is %q", got)
	}
	if err := writeOwnIdentity(h.ph); err != nil {
		t.Fatal(err)
	}
	own, err := procIdentity(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	if got := runningExecutable(h.ph, "/fallback"); got != own.Executable {
		t.Fatalf("the executable is %q, want %q", got, own.Executable)
	}
	// The record of a daemon that has ended names nothing that runs.
	b, _ := encode(DaemonIdentity{PID: os.Getpid(), Executable: own.Executable, StartNS: own.Start.UnixNano() - 1})
	if err := os.WriteFile(identityPath(h.ph), b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := runningExecutable(h.ph, "/fallback"); got != "/fallback" {
		t.Fatalf("an old record names %q", got)
	}
}

// TestSetupCommand: the command names no file of the old proof, and asks for
// each one that a setup without its option would drop.
func TestSetupCommand(t *testing.T) {
	x := newDirect(t)
	const none = "none"
	plain, targets := json.RawMessage(`{"version":1,"courier_panes":[],"lower_trust":[]}`), json.RawMessage(`[{"pane":"p1"}]`)
	proof := func(doc SetupV2) string {
		doc.Version, doc.Rules = 2, []FileSum{{Path: "/my policy.sb", SHA256: "0"}}
		return string(prettyJSON(doc))
	}
	for _, c := range []struct{ name, proof, file, want string }{
		{"no proof", none, "", ""},
		{"a proof", proof(SetupV2{Boundary: plain}), "", ""},
		{"a boundary of its own", proof(SetupV2{Boundary: json.RawMessage(`{"courier_panes":["p9"]}`)}), "", " --boundary <file>"},
		{"watch targets of the proof", proof(SetupV2{Boundary: plain, WatchTargets: targets}), "", " --watch-targets <file>"},
		{"resume targets of the proof", proof(SetupV2{Boundary: plain, ResumeTargets: targets}), "", " --resume-targets <file>"},
		{"a watch file", proof(SetupV2{Boundary: plain}), "watch-targets.json", " --watch-targets <file>"},
		{"a resume file", proof(SetupV2{Boundary: plain}), "resume-targets.json", " --resume-targets <file>"},
		{"no proof, a watch file", none, "watch-targets.json", " --watch-targets <file>"},
		{"no proof, a resume file", none, "resume-targets.json", " --resume-targets <file>"},
		{"an unreadable proof", "{", "", " --boundary <file> --watch-targets <file> --resume-targets <file>"},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, name := range append([]string{"setup.json"}, targetFiles...) {
				if err := os.Remove(x.path(name)); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
			}
			if c.proof != none {
				writeFile(t, x.dir, "setup.json", c.proof)
			}
			if c.file != "" {
				writeFile(t, x.dir, c.file, "[]\n")
			}
			if got, want := x.r.setupCommand(""), "herdsman daemon setup "+x.r.name+" --rule <file>"+c.want; got != want {
				t.Fatalf("%q, want %q", got, want)
			}
		})
	}
	if got := x.r.setupCommand("/other home"); !strings.HasPrefix(got, "herdsman daemon --private-home '/other home' setup ") {
		t.Fatalf("another private home: %q", got)
	}
}
