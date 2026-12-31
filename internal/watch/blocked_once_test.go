package watch

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

const (
	prompt      = "Password for one"
	otherPrompt = "Password for two"
)

// longScreen has more lines than each read takes, and all of them differ.
func longScreen(last string) string {
	var b strings.Builder
	for i := range 60 {
		b.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	return b.String() + last
}

func (r *waitRig) shows(name, screen string) {
	r.agents.screen[name], r.agents.status[name] = screen, "idle"
	if strings.Contains(screen, "Password") {
		r.agents.status[name] = "blocked"
	}
}

// says runs the waiter once more and checks how often it tells a block.
func (r *waitRig) says(when string, blocks int) {
	r.t.Helper()
	if out := r.wait("", nil); strings.Count(out, "BLOCKED") != blocks {
		r.t.Errorf("%s: %q, want %d blocks", when, out, blocks)
	}
}

// toldAtAWake is a waiter that told a new prompt of name because of an event.
func toldAtAWake(t *testing.T, name, stopAt string) *waitRig {
	t.Helper()
	r := newWaitRig(t)
	r.shows("im-a", longScreen("quiet"))
	r.shows("rv-1", longScreen("quiet"))
	r.says("before", 0)
	sample := r.saved(name)["hash-"]
	r.env["DEADLINE"] = "600"
	if out := r.wait(stopAt, func() { r.shows(name, longScreen(prompt)) }); strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "BLOCKED "+name+" Password for") {
		t.Fatalf("the wake printed %q, want one block of %s", out, name)
	}
	if after := r.saved(name)["hash-"]; after != sample {
		t.Errorf("the wake moved the scheduled sample from %q to %q", sample, after)
	}
	r.env["DEADLINE"] = "0"
	return r
}

// A prompt that was told at a wake is not told again by the next scheduled
// read. One that changes, or that comes again after an answer, is.
func TestAPromptToldAtAWakeIsToldOnce(t *testing.T) {
	for name, tc := range map[string]struct{ agent, stopAt string }{
		"implementer": {"im-a", ""}, "reviewer": {"rv-1", ""}, "implementer, then a stop": {"im-a", "rv-1 status"},
	} {
		t.Run(name, func(t *testing.T) {
			r := toldAtAWake(t, tc.agent, tc.stopAt)
			r.says("the same prompt", 0)
			r.says("the same prompt, a third time", 0)
		})
		t.Run(name+", changed", func(t *testing.T) {
			r := toldAtAWake(t, tc.agent, tc.stopAt)
			r.shows(tc.agent, longScreen(otherPrompt))
			r.says("a changed prompt", 1)
			r.says("the changed prompt again", 0)
			r.shows(tc.agent, longScreen(prompt))
			r.says("the first prompt again", 1)
		})
		t.Run(name+", back to the screen before it", func(t *testing.T) {
			r := toldAtAWake(t, tc.agent, tc.stopAt)
			r.shows(tc.agent, longScreen("quiet"))
			r.agents.status[tc.agent] = "blocked"
			r.says("another blocked screen", 1)
			r.says("that screen again", 0)
		})
		t.Run(name+", answered", func(t *testing.T) {
			r := toldAtAWake(t, tc.agent, tc.stopAt)
			r.shows(tc.agent, longScreen("quiet"))
			r.says("after the answer", 0)
			r.shows(tc.agent, longScreen(prompt))
			r.says("the same prompt after an answer", 1)
			r.says("that prompt again", 0)
		})
	}
}

// Empty lines at the end count as lines for a read, on both paths.
func TestAPromptAboveEmptyLinesIsToldOnce(t *testing.T) {
	for _, agent := range []string{"im-a", "rv-1"} {
		r := newWaitRig(t)
		r.shows(agent, longScreen("quiet"))
		r.says("before", 0)
		r.env["DEADLINE"] = "600"
		if out := r.wait("", func() { r.shows(agent, longScreen(prompt)+"\n\n\n\n") }); strings.Count(out, "BLOCKED "+agent) != 1 {
			t.Errorf("the wake printed %q, want one block", out)
		}
		r.env["DEADLINE"] = "0"
		r.says("the same prompt of "+agent, 0)
	}
}

// A wake looks for a prompt of a reviewer in more lines than the scheduled
// read, which takes it as answered. So a later wake tells it again.
func TestAWakeSeesAPromptAboveTheScheduledLines(t *testing.T) {
	r := newWaitRig(t)
	quiet := longScreen("quiet")
	r.shows("rv-1", quiet)
	r.says("before", 0)
	sample := r.saved("rv-1")["hash-"]
	wake := func(when string) {
		t.Helper()
		r.env["DEADLINE"] = "600"
		out := r.wait("", func() {
			r.shows("rv-1", prompt+"\n"+strings.Join(strings.Split(quiet, "\n")[31:], "\n"))
			r.agents.status["rv-1"] = "idle"
		})
		r.env["DEADLINE"] = "0"
		if strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "BLOCKED rv-1 Password for") {
			t.Errorf("%s printed %q, want one block", when, out)
		}
	}
	wake("the wake")
	if after := r.saved("rv-1")["hash-"]; after != sample {
		t.Errorf("the wake moved the scheduled sample from %q to %q", sample, after)
	}
	r.says("the scheduled read", 0)
	if saved := r.saved("rv-1"); saved["hash-"] != sample {
		t.Errorf("the sample is %q, want %q: its 30 lines are the same", saved["hash-"], sample)
	} else if _, ok := saved["blocked-"]; ok {
		t.Errorf("the scheduled read, which sees no prompt, keeps the block: %q", saved)
	}
	wake("the next wake")
}

// A wake names the prompt in the lines of the scheduled read, and one above
// them only where they name none.
func TestAWakeNamesThePromptInTheScheduledLines(t *testing.T) {
	above := "Password for earlier\n" + strings.Join(strings.Split(longScreen("quiet"), "\n")[31:60], "\n") + "\n"
	for name, tc := range map[string]struct {
		last   string
		status herdr.Status
		want   string
	}{
		"two prompts":                    {"Allow reads outside", "idle", "Allow reads outside"},
		"two prompts, blocked":           {"Allow reads outside", "blocked", "Allow reads outside"},
		"only the one above, blocked":    {"quiet", "blocked", "Password for"},
		"only the one above, not marked": {"quiet", "idle", "Password for"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newWaitRig(t)
			r.shows("rv-1", "quiet")
			r.says("before", 0)
			r.env["DEADLINE"] = "600"
			out := r.wait("", func() { r.agents.screen["rv-1"], r.agents.status["rv-1"] = above+tc.last, tc.status })
			if strings.Count(out, "\n") != 1 || !strings.HasPrefix(out, "BLOCKED rv-1 "+tc.want+" ") {
				t.Errorf("the wake printed %q, want one block with %q", out, tc.want)
			}
		})
	}
}

// A file that was cut off says nothing, so the prompt is told rather than lost.
func TestACutOffBlockIsToldAgain(t *testing.T) {
	for _, agent := range []string{"im-a", "rv-1"} {
		whole := toldAtAWake(t, agent, "").saved(agent)["blocked-"]
		for _, broken := range []string{whole[:len(whole)-1], whole[:len(whole)/2], whole[:1], "junk", whole + " more"} {
			t.Run(agent+" "+broken, func(t *testing.T) {
				r := toldAtAWake(t, agent, "")
				if err := os.WriteFile(filepath.Join(r.env["HERDSMAN_STATE"], "blocked-"+agent), []byte(broken), 0o600); err != nil {
					t.Fatal(err)
				}
				r.shows(agent, longScreen("quiet")) // the screen of the last sample, blocked now
				r.agents.status[agent] = "blocked"
				r.says("the first read", 1)
				r.says("the second read", 0)
			})
		}
	}
}

// The same in the watchers that go on after a wake.
func TestAWatcherTellsAPromptAtAWakeOnce(t *testing.T) {
	for name, watcher := range map[string]func(context.Context, Env, Deps) int{"im-a": Implementers, "rv-1": Reviewer} {
		t.Run(name, func(t *testing.T) {
			r := newWaitRig(t)
			r.env["HERDSMAN_REVIEWER_PANE"] = "exec:rv-1"
			r.shows(name, longScreen("quiet"))
			now, event, sleeps := time.Now(), new(atomic.Bool), 0
			var out bytes.Buffer
			code := watcher(context.Background(), func(k string) (string, bool) { v, ok := r.env[k]; return v, ok }, Deps{Stdout: &out, Stderr: &out, Agents: r.agents,
				Now: func() time.Time { return now }, event: event,
				Sleep: func(d time.Duration) bool {
					switch sleeps++; sleeps {
					case 1: // an event with the new prompt
						r.shows(name, longScreen(prompt))
						event.Store(true)
					case 2: // the next scheduled read
						now = now.Add(d)
					default:
						return false
					}
					return true
				}})
			if code != 0 || sleeps != 3 || strings.Count(out.String(), "BLOCKED") != 1 {
				t.Errorf("exit %d after %d sleeps, %q, want one block", code, sleeps, out.String())
			}
		})
	}
}

// A wake for one agent moves neither the count for a stall nor the sample of
// another one.
func TestAWakeForAnotherAgentLeavesTheStallCount(t *testing.T) {
	r := newWaitRig(t)
	r.shows("im-a", "Pursuing goal")
	r.shows("rv-1", "quiet")
	r.says("first", 0)
	before := r.saved("im-a")
	r.env["DEADLINE"] = "600"
	if out := r.wait("", func() { r.shows("im-a", "Pursuing goal, later"); r.shows("rv-1", prompt) }); !strings.HasPrefix(out, "BLOCKED rv-1 ") {
		t.Fatalf("the wake printed %q", out)
	}
	after := r.saved("im-a")
	if before["stall-"] != "0" || after["stall-"] != "1" || after["hash-"] != before["hash-"] { // the 1 is of the scheduled read
		t.Errorf("saved %q, then %q", before, after)
	}
}

// An earlier version keeps an empty file for a block, and tells a block when
// the screen is not that of its last scheduled read. It ignores the text of a
// file from this version.
func TestABlockSavedByAnEarlierVersion(t *testing.T) {
	stale := func(screen string) string { return hash(screen) + " " + hash(screen) + " end" }
	for name, tc := range map[string]struct {
		sample, file string // what the earlier version left
		screen       string
		blocks       int
	}{
		"told at a scheduled read":                 {prompt, "", prompt, 0},
		"told at a scheduled read, changed since":  {prompt, "", otherPrompt, 1},
		"told at a wake":                           {"quiet", "", prompt, 1},
		"going back and forth, the last one told":  {otherPrompt, stale(prompt), otherPrompt, 0},
		"going back and forth, an older one again": {otherPrompt, stale(prompt), prompt, 1},
	} {
		for _, agent := range []string{"im-a", "rv-1"} {
			t.Run(name+" "+agent, func(t *testing.T) {
				r := newWaitRig(t)
				for file, text := range map[string]string{"hash-": hash(tc.sample), "blocked-": tc.file} {
					if err := os.WriteFile(filepath.Join(r.env["HERDSMAN_STATE"], file+agent), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				r.shows(agent, tc.screen)
				r.says("the first read", tc.blocks)
				r.says("the second read", 0)
				// What an earlier version needs after going back.
				if saved := r.saved(agent); saved["hash-"] != hash(tc.screen) {
					t.Errorf("saved %q", saved)
				} else if _, ok := saved["blocked-"]; !ok {
					t.Errorf("the block is not saved: %q", saved)
				}
			})
		}
	}
}
