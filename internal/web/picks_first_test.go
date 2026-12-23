package web

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/arafathusayn/herdsman/internal/choices"
)

// A30: "Yes" to the previous choice needs no probe: GET /api/catalog?probe=0
// offers the saved picks as the kinds, and a route that starts exactly the
// saved picks is planned from them while the catalog was never built.
func TestSavedPicksStartWithoutProbe(t *testing.T) {
	f := newRouteFixture(t)
	var calls atomic.Int32
	f.srv.catalog = newCatalogSource(fakeRunner(realOutputs(t), nil, &calls))
	st := &choices.Store{Path: filepath.Join(t.TempDir(), "herdsman", "choices.json")}
	if err := st.Save(
		choices.Pick{Role: "orchestrator", Runner: "herdr", Harness: "claude", Model: "fable", Effort: "medium"},
		choices.Pick{Role: "reviewer", Runner: "subagent", Harness: "codex", Model: "m-r", Effort: "low"},
	); err != nil {
		t.Fatal(err)
	}
	f.srv.cfg.Choices = st

	res := f.request(t, http.MethodGet, "/api/catalog?probe=0", "", f.authed)
	var c Catalog
	if err := json.NewDecoder(res.Body).Decode(&c); err != nil {
		t.Fatal(err)
	}
	if !c.FromPicks || len(c.Kinds) != 1 || c.Kinds[0].Kind != "claude" || len(c.Kinds[0].Models) != 1 ||
		c.Kinds[0].Models[0].ID != "fable" || c.Kinds[0].Models[0].Efforts[0] != "medium" || !c.Kinds[0].Checkpointer {
		t.Fatalf("catalog from picks %+v", c)
	}
	if code, out := f.post(t, f.orchestrator()); code != 200 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	if calls.Load() != 0 {
		t.Fatalf("%d probe commands ran", calls.Load())
	}
	// A request that is not the saved pick waits for the real catalog.
	req := f.orchestrator()
	req.Name, req.Effort = "orch-2", "high"
	if code, out := f.post(t, req); code != 200 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	if calls.Load() == 0 {
		t.Fatal("a new pick was started without the probe")
	}
	// After the probe ran, the saved pick is still started as saved, even
	// when the probed list no longer has its model: Yes never depends on
	// whether a probe finished.
	if err := st.Save(choices.Pick{Role: "orchestrator", Runner: "herdr", Harness: "claude", Model: "claude-gone-1", Effort: "medium"}); err != nil {
		t.Fatal(err)
	}
	req = f.orchestrator()
	req.Name, req.Model = "orch-3", "claude-gone-1"
	if code, out := f.post(t, req); code != 200 || !out.OK {
		t.Fatalf("saved pick after the probe: %d %+v", code, out)
	}
}

// A saved default pick of another kind starts as saved, but never with the
// checkpointer, which reads Claude Code, Codex and Antigravity (agy)
// transcripts only.
func TestSavedDefaultPickRefusesTheCheckpointer(t *testing.T) {
	f := newRouteFixture(t)
	st := &choices.Store{Path: filepath.Join(t.TempDir(), "herdsman", "choices.json")}
	if err := st.Save(choices.Pick{Role: "orchestrator", Runner: "herdr", Harness: "pi"}); err != nil {
		t.Fatal(err)
	}
	f.srv.cfg.Choices = st
	req := f.orchestrator()
	req.Kind, req.Model, req.Effort = "pi", "", ""
	if code, out := f.post(t, req); code != 400 || out.Field != "checkpointer" || !strings.Contains(out.Error, "Claude Code, Codex and Antigravity (agy)") {
		t.Fatalf("%d %+v", code, out)
	}
	req.Checkpointer.On = false
	if code, out := f.post(t, req); code != 200 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
}

// A saved agy default pick starts with the checkpointer on, as Claude Code
// and Codex do.
func TestSavedAgyPickStartsWithCheckpointer(t *testing.T) {
	f := newRouteFixture(t)
	st := &choices.Store{Path: filepath.Join(t.TempDir(), "herdsman", "choices.json")}
	if err := st.Save(choices.Pick{Role: "orchestrator", Runner: "herdr", Harness: "agy"}); err != nil {
		t.Fatal(err)
	}
	f.srv.cfg.Choices = st
	res := f.request(t, http.MethodGet, "/api/catalog?probe=0", "", f.authed)
	var c Catalog
	if err := json.NewDecoder(res.Body).Decode(&c); err != nil {
		t.Fatal(err)
	}
	if a := c.kind("agy"); a == nil || !a.Checkpointer {
		t.Fatalf("catalog from picks %+v", c)
	}
	req := f.orchestrator()
	req.Kind, req.Model, req.Effort = "agy", "", ""
	code, out := f.post(t, req)
	if code != 200 || !out.OK {
		t.Fatalf("%d %+v", code, out)
	}
	var methods []string
	for _, r := range mutations(f.herdr) {
		methods = append(methods, r.Method)
	}
	want := []string{"tab.create", "agent.start", "agent.prompt", "pane.split", "pane.rename", "pane.send_text", "pane.send_keys"}
	if !slices.Equal(methods, want) || out.CheckpointerPane == "" {
		t.Fatalf("methods = %v, result = %+v", methods, out)
	}
}
