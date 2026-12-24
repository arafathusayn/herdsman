package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/daemon"
	"github.com/arafathusayn/herdsman/internal/doctor"
)

// The doctor names each route whose setup proof is stale and the command that
// renews it. The exit code stays 0 and nothing is written to the inbox.
func TestDoctorNamesStaleSetups(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HERDSMAN_STATE_DIR", "")
	t.Setenv("HERDSMAN_PRIVATE_HOME", home)
	fakeDoctor(t, false)
	probes := doctorProbes
	doctorProbes = func() doctor.Probes {
		p := probes()
		p.StaleSetups = configuredDoctorProbes().StaleSetups
		return p
	}
	if out, _, code := call(t, "doctor"); code != 0 || strings.Contains(out, " setup ") {
		t.Fatalf("no route is registered: %d %q", code, out)
	}
	// The proof of another version: its binary is not this one.
	box := filepath.Join(home, "repo-r")
	write := func(path string, v any) {
		t.Helper()
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(box, "setup.json"), daemon.SetupV2{Version: 2, Inbox: box, PolicyVerified: true, Rules: []daemon.FileSum{{Path: "/policy.sb", SHA256: "0"}},
		Binary: daemon.FileSum{Path: "/old/herdsman", SHA256: "0"}, Boundary: json.RawMessage(`{"version":1}`)})
	write(filepath.Join(home, "daemon", "routes.json"), daemon.RoutesFile{Version: 1, Routes: map[string]daemon.RouteEntry{"r": {Inbox: box, Repo: "repo"}}})
	const command, note = "herdsman daemon setup r --rule <file>", "choose and read the policy files that apply now; the setup approves the files you name"
	out, errOut, code := call(t, "doctor")
	if want := "\nwarn setup route r: setup proof stale or missing; its inbox stays stopped until a person runs: " + command + " (" + note + ")\n"; code != 0 || errOut != "" || strings.Count(out, want) != 1 {
		t.Errorf("exit %d, %q, want one %q in:\n%s", code, errOut, want, out)
	}
	out, _, code = call(t, "doctor", "--json")
	var report doctorReport
	if err := json.Unmarshal([]byte(out), &report); err != nil || code != 0 || !report.OK {
		t.Fatalf("exit %d, %v: %s", code, err, out)
	}
	var got []doctor.Setup
	for _, c := range report.Checks {
		if c.Setup != nil {
			got = append(got, *c.Setup)
		}
	}
	if len(got) != 1 || got[0] != (doctor.Setup{Route: "r", Command: command, Note: note}) {
		t.Errorf("--json names %v", got)
	}
	if _, err := os.Lstat(filepath.Join(box, "state")); err == nil {
		t.Error("the doctor wrote to the inbox")
	}
}
