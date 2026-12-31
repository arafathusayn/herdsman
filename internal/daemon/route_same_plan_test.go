package daemon

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/route"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
	"github.com/arafathusayn/herdsman/sdk/rpc"
)

// A start whose pair waits for approval goes on by the same call alone. Another
// prompt, pairing or variable prints the same plan, and must not approve the
// pair of the first call or deliver its work.
func TestUpGoesOnOnlyWithWhatItAsksFor(t *testing.T) {
	const live, test = "[launch]\ncommand = [\"claude\"]\n[launch.env]\nTARGET = \"live-value\"\n", "[launch]\ncommand = [\"claude\"]\n[launch.env]\nTARGET = \"test-value\"\n"
	for _, onCore := range []bool{true, false} {
		name := "herdr-tui"
		if onCore {
			name = "herdr-core"
		}
		t.Run(name, func(t *testing.T) {
			r := newSoloRoute(t, onCore)
			if !onCore { // Alone, the TUI's orchestrator has no pair.
				r.req.NoAdjutant, r.req.AdjutantCommand = false, "claude"
				if err := os.MkdirAll(filepath.Join(r.h.home, ".claude"), 0o700); err != nil {
					t.Fatal(err)
				}
				mustWrite(t, filepath.Join(r.h.home, ".claude", "settings.json"), "{}\n")
			}
			r.req.OrchestratorCommand, r.req.Prompt = "", "ORIGINAL WORK"
			r.req.ConfigPath = writeLaunchConfig(t, r.h.dir, live)
			for goOn := range 3 {
				if err := r.up(false, goOn > 0); err != nil {
					t.Fatal(err)
				}
				waitHalt(t, r.c, r.repo)
				if strings.Contains(latestStart(t, r.h, r.repo).Reason, pendingPair) {
					break
				}
			}
			before := latestStart(t, r.h, r.repo)
			if before.State != ops.OpStopped || !strings.Contains(before.Reason, pendingPair) {
				t.Fatalf("the pair does not wait: %s %q", before.State, before.Reason)
			}
			// Whoever called last could approve the pair.
			caller := route.Caller{PID: 1, TTY: "/dev/ttys-first"}
			key := route.UpKey(r.repo, "harbor")
			r.h.d.callers.Set(key, caller)
			for name, edit := range map[string]func(*daemonv1.UpRequest){
				"the prompt":             func(q *daemonv1.UpRequest) { q.Prompt = "OTHER WORK" },
				"the pairing":            func(q *daemonv1.UpRequest) { q.PairManual = true },
				"the prompt and pairing": func(q *daemonv1.UpRequest) { q.Prompt, q.PairManual = "OTHER WORK", true },
				"a variable":             func(*daemonv1.UpRequest) { writeLaunchConfig(t, r.h.dir, test) },
			} {
				t.Run(name, func(t *testing.T) {
					prompt := r.req.Prompt
					defer func() {
						r.req.Prompt, r.req.PairManual = prompt, false
						writeLaunchConfig(t, r.h.dir, live)
					}()
					edit(r.req)
					err := r.up(false, false)
					if codeOf(err) != rpc.FailedPrecondition || !strings.Contains(err.Error(), "different plan") || !strings.Contains(err.Error(), route.BeginAgain("harbor")) || !strings.Contains(err.Error(), "herdsman up harbor --continue") {
						t.Fatalf("up: %v", err)
					}
					for _, secret := range []string{"WORK", "live-value", "test-value", "TARGET"} {
						if strings.Contains(err.Error(), secret) {
							t.Errorf("the message holds %s: %v", secret, err)
						}
					}
					if now := latestStart(t, r.h, r.repo); !reflect.DeepEqual(now, before) {
						t.Errorf("the start changed: %+v", now)
					}
					if got, _ := r.h.d.callers.Get(key); got != caller {
						t.Errorf("the refused caller was published: %+v", got)
					}
				})
			}
			if err := r.up(false, false); err != nil {
				t.Fatalf("the same call: %v", err)
			}
			waitHalt(t, r.c, r.repo)
			if got, _ := r.h.d.callers.Get(key); got.PID != os.Getpid() || latestStart(t, r.h, r.repo).ID != before.ID {
				t.Fatalf("the same call did not go on: %+v", got)
			}
		})
	}
}
