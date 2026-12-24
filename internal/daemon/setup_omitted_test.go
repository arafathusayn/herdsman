package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// promptHook runs hook once, when the question about removing a file is
// printed and before it is answered.
type promptHook struct {
	bytes.Buffer
	hook func()
}

func (w *promptHook) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if w.hook != nil && strings.Contains(w.String(), "Remove ") {
		hook := w.hook
		w.hook = nil
		hook()
	}
	return n, err
}

const (
	targetID     = `{"pane":"p1","session":{"agent":"claude","kind":"id","source":"hook","value":"s1"}}`
	watchTarget  = "[" + targetID + "]"
	resumeTarget = `{"reader":` + targetID + "}"
)

// A setup that is answered while the target files change removes only what the
// person saw: it records nothing and says to run it again.
func TestSetupRefusesTargetsThatChangedMeanwhile(t *testing.T) {
	type inbox struct{ watch, resume string }
	for name, meanwhile := range map[string]func(t *testing.T, h *harness, sup *Supervisor, box inbox){
		"another setup records both": func(t *testing.T, h *harness, sup *Supervisor, box inbox) {
			watch := writeFile(t, h.dir, "watch.json", watchTarget)
			if out, errOut, code := adminRun(h, sup, strings.NewReader(strings.Repeat("y\n", 6)), nil, true,
				"setup", "r", "--rule", h.rules, "--watch-targets", watch, "--resume-targets", box.resume); code != 0 {
				t.Errorf("the other setup: exit %d %q %q", code, out, errOut)
			}
		},
		"the absent file appears": func(t *testing.T, _ *harness, _ *Supervisor, box inbox) {
			writeFile(t, filepath.Dir(box.watch), filepath.Base(box.watch), watchTarget)
		},
		"the file to remove changes": func(t *testing.T, _ *harness, _ *Supervisor, box inbox) {
			writeFile(t, filepath.Dir(box.resume), filepath.Base(box.resume), "{}")
		},
		"the file to remove goes": func(t *testing.T, _ *harness, _ *Supervisor, box inbox) {
			if err := os.Remove(box.resume); err != nil {
				t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, sup := newSup(t, "linux")
			_, _, dir := h.route("r")
			box := inbox{filepath.Join(dir, "watch-targets.json"), filepath.Join(dir, "resume-targets.json")}
			writeFile(t, dir, "resume-targets.json", resumeTarget)
			read := func() string {
				var all strings.Builder
				for _, p := range []string{box.watch, box.resume, filepath.Join(dir, "setup.json")} {
					b, err := os.ReadFile(p)
					if err != nil {
						b = []byte("none")
					}
					all.Write(append(b, '|'))
				}
				return all.String()
			}
			var before string
			out := &promptHook{hook: func() {
				meanwhile(t, h, sup, box)
				before = read()
			}}
			var errOut bytes.Buffer
			a := &AdminEnv{Getenv: func(k string) string {
				if k == "HERDSMAN_PRIVATE_HOME" {
					return h.ph
				}
				return ""
			}, Stdin: strings.NewReader(strings.Repeat("y\n", 7)), Stdout: out, Stderr: &errOut, Version: testVersion, Supervisor: sup, Attended: true}
			code := RunDaemon(a, []string{"setup", "r", "--rule", h.rules})
			if out.hook != nil {
				t.Fatalf("no question about the file: %s", out.String())
			}
			if code != 2 || !strings.Contains(errOut.String(), "run setup again") {
				t.Errorf("exit %d %q", code, errOut.String())
			}
			if after := read(); after != before {
				t.Errorf("the refused setup changed the inbox:\n%s\nbefore\n%s", after, before)
			}
		})
	}
}

// The daemon decides by what a request says of each target file it leaves out,
// and a preview answers as the call does. A refusal changes nothing.
func TestPutSetupChecksOmittedTargets(t *testing.T) {
	h := newHarness(t)
	_, _, dir := h.route("r")
	s := &messageService{h.d}
	watch, proof := filepath.Join(dir, "watch-targets.json"), filepath.Join(dir, "setup.json")
	sum := sha256Hex([]byte(watchTarget))
	for _, c := range []struct {
		name    string
		file    string // "": no watch targets file
		targets string
		saw     *daemonv1.OmittedTarget
		want    rpc.Code // "": recorded
		removed bool
	}{
		{name: "no word, no file"},
		{name: "no word, a file", file: watchTarget, want: rpc.FailedPrecondition},
		{name: "absent, no file", saw: &daemonv1.OmittedTarget{Absent: true}},
		{name: "absent, a file", file: watchTarget, saw: &daemonv1.OmittedTarget{Absent: true}, want: rpc.FailedPrecondition},
		{name: "removal, the file", file: watchTarget, saw: &daemonv1.OmittedTarget{RemoveSha256: sum}, removed: true},
		{name: "removal, another file", file: "[]", saw: &daemonv1.OmittedTarget{RemoveSha256: sum}, want: rpc.FailedPrecondition},
		{name: "removal, no file", saw: &daemonv1.OmittedTarget{RemoveSha256: sum}, want: rpc.FailedPrecondition},
		{name: "an empty word", saw: &daemonv1.OmittedTarget{}, want: rpc.InvalidArgument},
		{name: "both words", file: watchTarget, saw: &daemonv1.OmittedTarget{Absent: true, RemoveSha256: sum}, want: rpc.InvalidArgument},
		{name: "given and left out", targets: watchTarget, saw: &daemonv1.OmittedTarget{Absent: true}, want: rpc.InvalidArgument},
		{name: "given over a file", file: "[]", targets: watchTarget},
	} {
		t.Run(c.name, func(t *testing.T) {
			if err := os.Remove(watch); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if c.file != "" {
				writeFile(t, dir, "watch-targets.json", c.file)
			}
			before, _ := os.ReadFile(proof)
			req := func(dry bool) *daemonv1.PutSetupRequest {
				return &daemonv1.PutSetupRequest{Route: routeID("r"), Rules: []string{h.rules}, PolicyVerified: true, BoundaryJson: `{"version":1,"case":"` + c.name + `"}`,
					WatchTargetsJson: c.targets, WatchTargetsOmitted: c.saw, DryRun: dry}
			}
			for _, dry := range []bool{true, false} {
				_, err := s.PutSetup(context.Background(), req(dry))
				if (err == nil) != (c.want == "") || err != nil && codeOf(err) != c.want {
					t.Fatalf("dry run %v: %v, want %q", dry, err, c.want)
				}
				if (dry || c.want != "") && c.file != "" {
					if b, err := os.ReadFile(watch); err != nil || string(b) != c.file {
						t.Fatalf("dry run %v changed the file: %q %v", dry, b, err)
					}
				}
			}
			after, _ := os.ReadFile(proof)
			if changed := !bytes.Equal(before, after); changed != (c.want == "") {
				t.Fatalf("the proof changed: %v", changed)
			}
			if c.removed && exists(watch) {
				t.Fatal("the approved removal left the file")
			}
			if c.want == "" {
				var doc SetupV2
				if json.Unmarshal(after, &doc) != nil || string(doc.WatchTargets) != "null" && c.targets == "" {
					t.Fatalf("the proof names targets: %s", doc.WatchTargets)
				}
			}
		})
	}
}

// Something at a target's path that is no readable file has no checksum to
// approve, so setup leaves it to the person.
func TestSetupLeavesAnOddTargetFileAlone(t *testing.T) {
	h, _, sup := newSup(t, "linux")
	_, _, dir := h.route("r")
	link := filepath.Join(dir, "watch-targets.json")
	if err := os.Symlink(h.rules, link); err != nil {
		t.Fatal(err)
	}
	_, errOut, code := adminRun(h, sup, strings.NewReader(strings.Repeat("y\n", 7)), nil, true, "setup", "r", "--rule", h.rules)
	if code != 2 || !strings.Contains(errOut, "nothing recorded") || !exists(link) {
		t.Fatalf("exit %d %q", code, errOut)
	}
}
