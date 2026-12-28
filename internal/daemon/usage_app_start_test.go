package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/runtime"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/attach"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// The person can change between the start of a tool and the moment when its process
// is known. Nobody gets the day or the tokens of that session then.
func TestASignInThatChangesDuringAStartInTheApp(t *testing.T) {
	// The database alone changes: the receiver has not read it yet.
	quietly := func(a *appHarness) {
		p, err := a.d.providerOf(usageOrg())
		if err == nil {
			err = store.SignInUsage(a.d.acctDB, "acme", store.UsagePerson{Issuer: p.Issuer, Subject: "bob", Email: "signed-in@example.com", Client: p.Client(), SignIn: "another", SignedIn: a.d.now()})
		}
		if err != nil {
			a.t.Error(err)
		}
	}
	for name, change := range map[string]func(*appHarness){
		"another person":                   func(a *appHarness) { a.signIn("bob") },
		"another person, not seen yet":     quietly,
		"the same person in another one":   func(a *appHarness) { a.signIn("ada") },
		"somebody else and then she again": func(a *appHarness) { a.signIn("bob"); a.signIn("ada") },
	} {
		for when, hook := range map[string]func(*appHarness, func()){
			"before the app answers": func(a *appHarness, f func()) { a.before = f },
			"when its process is looked at": func(a *appHarness, f func()) {
				first := true
				once := func() {
					if first {
						first = false
						f()
					}
				}
				a.before = func() { a.procs.looking.Store(&once) }
			},
		} {
			t.Run(name+" "+when, func(t *testing.T) {
				a := newAppHarness(t)
				a.signIn("ada")
				hook(a, func() {
					change(a)
					agreeFor(t, a.d, "acme", "antigravity", "https://a.example", "https://b.example")
				})
				a.start("agy")
				id := filepath.Base(filepath.Dir(a.args[1]))
				a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), "harbor-orchestrator: "+appChanged) })
				if events, raw := a.waiting(); len(events) != 0 || a.secretOf(id) != "" || a.sessions() != 0 {
					t.Errorf("it counts: %s", raw)
				}
			})
		}
	}
}

// The same between the moment when a launch on core gets its settings and the one
// when it is registered.
func TestASignInThatChangesDuringAStartOnCore(t *testing.T) {
	settings, _ := usageSettings(t)
	h, w, row := startOnCore(t, settings, true, func(d *Daemon) { signInFor(t, d, "acme", usageOrg("claude"), "bob") })
	if got := w.Execed(row.LaunchIntent); !slices.Equal(got, []string{"/usr/local/bin/claude"}) {
		t.Errorf("%q", got)
	}
	events, err := store.NextUsageEvents(h.d.acctDB, store.UsageQueue{Org: "acme", Endpoint: "https://a.example"}, 100)
	if err != nil || len(events) != 0 {
		t.Errorf("%v, %v", events, err)
	}
	if got := reasons(t, h.d); !slices.Equal(got, []string{appChanged}) {
		t.Errorf("%q", got)
	}
}

// Every start takes the pane of the one before, whatever it starts.
func TestAnotherToolInThePaneEndsTheReports(t *testing.T) {
	for name, change := range map[string]func(*appHarness) (kind string){
		"one that reports nothing": func(*appHarness) string { return "codex" },
		"one that nobody knows":    func(*appHarness) string { return "gemini" },
		"the same in a container": func(a *appHarness) string {
			a.mu.Lock()
			a.settings = &configv1.Usage{Enabled: a.settings.Enabled, ReceiverPort: a.settings.ReceiverPort, Orgs: a.settings.Orgs, SandboxPrograms: []string{"agy"}}
			a.mu.Unlock()
			a.d.checkUsage()
			return "agy"
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			id, secret := a.reporting() // Its process lives on.
			a.start(change(a))
			a.eventually("its end", func() bool { return a.secretOf(id) == "" && a.line(secret) == http.StatusNotFound })
		})
	}
	t.Run("one that fails", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		id, secret := a.reporting()
		a.srv.Handle("agent.start", func(map[string]any) (any, string) { return nil, "timeout" })
		if _, err := a.provider().EnsureExecution(t.Context(), runtime.Intent{Name: "x", Kind: "codex", Pane: a.pane, Timeout: time.Second}); err == nil {
			t.Fatal("it did not fail")
		}
		time.Sleep(200 * time.Millisecond) // some looks of the scheduler
		if a.secretOf(id) == "" || a.line(secret) != http.StatusOK {
			t.Error("the first one does not report any more")
		}
	})
}

// draw runs the status line of the last agent, as the tool does, and waits until its
// message is sent.
func (a *appHarness) draw(line []byte) {
	a.t.Helper()
	curl, err := exec.LookPath("curl")
	if _, jq := exec.LookPath("jq"); err != nil || jq != nil {
		a.t.Skip("no curl or jq")
	}
	var s struct{ StatusLine struct{ Command string } }
	raw, err := os.ReadFile(a.args[1])
	if err := errors.Join(err, json.Unmarshal(raw, &s)); err != nil {
		a.t.Error(err)
		return
	}
	bin := a.t.TempDir()
	sent := filepath.Join(bin, "sent")
	if err := os.WriteFile(filepath.Join(bin, "curl"), []byte("#!/bin/sh\n"+curl+" \"$@\"\n: >"+sent+"\n"), 0o700); err != nil {
		a.t.Error(err)
		return
	}
	cmd := exec.Command("sh", "-c", s.StatusLine.Command)
	cmd.Env, cmd.Stdin = []string{"PATH=" + bin + ":" + os.Getenv("PATH"), "HOME=" + a.home}, bytes.NewReader(line)
	if out, err := cmd.CombinedOutput(); err != nil {
		a.t.Errorf("%v, %s", err, out)
	}
	for end := time.Now().Add(3 * time.Second); !isThere(sent) && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
	}
}

func (a *appHarness) tokens() (input, output any, complete any) {
	a.t.Helper()
	events, _ := a.waiting()
	for _, e := range events {
		if e.Name == usage.EventTokens {
			input, output, complete = e.Attributes["tokens.input"], e.Attributes["tokens.output"], e.Attributes["tokens.complete"]
		}
	}
	return input, output, complete
}

// The tool shows its line at once, and before herdsman knows its process.
func TestTheFirstReadingInTheAppIsNotLost(t *testing.T) {
	for name, c := range map[string]struct {
		early, late   [][]byte
		input, output float64
		complete      bool
	}{
		"a new conversation": {
			early: [][]byte{usagetest.Antigravity("x", 0, 0, 0)},
			late:  [][]byte{usagetest.Antigravity("x", 8, 100, 8), usagetest.Antigravity("x", 16, 100, 8)},
			input: 200, output: 16, complete: true,
		},
		"a call before its process is known": {
			early: [][]byte{usagetest.Antigravity("x", 0, 0, 0), usagetest.Antigravity("x", 8, 100, 8)},
			late:  [][]byte{usagetest.Antigravity("x", 16, 100, 8)},
			input: 200, output: 16, complete: true,
		},
		// Nobody can tell the first call of a conversation whose first reading is lost
		// from the last one of a conversation that is resumed.
		"a resumed conversation, or one whose first reading is lost": {
			late:  [][]byte{usagetest.Antigravity("x", 8, 100, 8), usagetest.Antigravity("x", 16, 100, 8)},
			input: 100, output: 8, complete: false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAppHarness(t)
			a.signIn("ada")
			agreeFor(t, a.d, "acme", "antigravity", "https://a.example", "https://b.example")
			a.before = func() {
				for _, line := range c.early {
					a.draw(line)
				}
				if events, raw := a.waiting(); len(events) != 0 {
					t.Errorf("something is counted before the process is known: %s", raw)
				}
			}
			a.start("agy")
			a.settle()
			for _, line := range c.late {
				a.draw(line)
			}
			if input, output, complete := a.tokens(); input != c.input || output != c.output || complete != c.complete {
				t.Errorf("%v, %v, %v", input, output, complete)
			}
		})
	}
	// Nothing of a start that is not known for certain is counted.
	t.Run("its process is not known", func(t *testing.T) {
		a := newAppHarness(t)
		a.signIn("ada")
		agreeFor(t, a.d, "acme", "antigravity", "https://a.example", "https://b.example")
		a.runs = func([]string) {}
		a.before = func() {
			a.draw(usagetest.Antigravity("x", 0, 0, 0))
			a.draw(usagetest.Antigravity("x", 8, 100, 8))
		}
		a.start("agy")
		a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), appNoProcess) })
		if events, raw := a.waiting(); len(events) != 0 || a.sessions() != 0 {
			t.Errorf("%s", raw)
		}
	})
}

func TestAContainerProgramInTheAppIsNotCounted(t *testing.T) {
	for _, program := range []string{"agy", "/opt/boxes/agy"} {
		a := newAppHarness(t)
		a.signIn("ada")
		a.mu.Lock()
		a.settings = &configv1.Usage{Enabled: a.settings.Enabled, ReceiverPort: a.settings.ReceiverPort, Orgs: a.settings.Orgs, SandboxPrograms: []string{program}}
		a.mu.Unlock()
		a.d.checkUsage()
		a.start("agy", "-c")
		if !slices.Equal(a.args, []string{"-c"}) || len(a.folders()) != 0 {
			t.Errorf("%q, %v", a.args, a.folders())
		}
		a.eventually("the reason", func() bool {
			return strings.Contains(a.uncounted(), "harbor-orchestrator: sessions in a container are not counted")
		})
		if a.sessions() != 0 {
			t.Error("a session began")
		}
	}
}

// What a start left to do in the background ends with the daemon.
func TestNothingOfAStartGoesOnAfterTheDaemon(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	asked, answer := make(chan struct{}, 9), make(chan struct{})
	a.srv.Handle("pane.process_info", func(map[string]any) (any, string) {
		asked <- struct{}{}
		<-answer
		return map[string]any{"process_info": map[string]any{"foreground_processes": []map[string]any{{"pid": a.pid, "argv": append([]string{"agy"}, a.args...)}}}}, ""
	})
	a.start("agy")
	<-asked
	began := time.Now()
	a.harness.stop()
	if took := time.Since(began); took > time.Second {
		t.Errorf("the stop took %v", took)
	}
	id := a.folders()[0].Name()
	if a.secretOf(id) != "" {
		t.Error("the secret is still there")
	}
	// A later daemon can have this folder now.
	if err := os.WriteFile(filepath.Join(a.d.usageApp.folder(id), "secret"), []byte("of the next one"), 0o600); err != nil {
		t.Fatal(err)
	}
	close(answer)
	time.Sleep(300 * time.Millisecond)
	if a.secretOf(id) != "of the next one" || len(asked) != 0 {
		t.Errorf("it went on: %d more questions", len(asked))
	}
}

// A settings file on a file system that hangs holds up few starts, and not the stop.
func TestAPreparationThatHangs(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	hanging, release := make(chan struct{}, 99), make(chan struct{})
	a.d.usageApp.find = func(string, string, []string) (attach.Found, error) {
		hanging <- struct{}{}
		<-release
		return attach.Found{}, nil
	}
	began := time.Now()
	const starts = 3 * appPreparations
	for range starts {
		a.start("agy", "-c")
		if !slices.Equal(a.args, []string{"-c"}) {
			t.Errorf("%q", a.args)
		}
	}
	if took := time.Since(began); len(hanging) != appPreparations || took > (appPreparations+2)*appPrepare {
		t.Errorf("%d hang after %v", len(hanging), took)
	}
	a.eventually("the reason", func() bool { return strings.Contains(a.uncounted(), appLate) })
	began = time.Now()
	a.harness.stop()
	if took := time.Since(began); took > appStop+time.Second {
		t.Errorf("the stop took %v", took)
	}
	close(release)
	a.d.usageApp.work.Wait()
	if isThere(a.d.usageApp.root()) {
		t.Error("it made a folder after the stop")
	}
}

func TestTheStatusNamesAnAgentWithoutNumbers(t *testing.T) {
	a := newAppHarness(t)
	a.signIn("ada")
	silent := func() (out []string) {
		got, err := usageRPC{a.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, one := range got.GetNoNumbersYet() {
			out = append(out, one.GetService()+"/"+one.GetAgent())
		}
		return out
	}
	a.before = func() {
		if got := silent(); len(got) != 0 {
			t.Errorf("before it counts: %q", got)
		}
	}
	_, secret := a.reporting()
	if got := silent(); !slices.Equal(got, []string{"antigravity/harbor-orchestrator"}) || strings.Contains(a.uncounted(), "harbor") {
		t.Errorf("%q, %s", got, a.uncounted())
	}
	if a.line(secret) != http.StatusOK || len(silent()) != 0 {
		t.Errorf("after its first line: %q", silent())
	}
}
