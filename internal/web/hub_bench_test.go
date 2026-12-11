package web

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
	"github.com/arafathusayn/herdsman/internal/route"
)

const benchRouteMD = "# Route bench\n\nOrchestrator: the bench, pane w1:p1.\n\n" +
	"## Task table\n\n| Task | Agent | Pane |\n| --- | --- | --- |\n" +
	"| work | im-bench | w1:p2 |\n\n## Run state\n\n- 10:00 started\n"

// BenchmarkHubRefreshChangedRoute is one hub refresh after the route file
// changed, with the folder holding many documents: the parse rereads the
// file and the view lists the folder once, not twice.
func BenchmarkHubRefreshChangedRoute(b *testing.B) {
	const files = 2000
	fake := herdrtest.Start(b)
	proj := b.TempDir()
	dir := filepath.Join(proj, ".herdsman", "bench-2026-10-24")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		b.Fatal(err)
	}
	file := filepath.Join(dir, route.RouteFile)
	if err := os.WriteFile(file, []byte(benchRouteMD), 0o644); err != nil {
		b.Fatal(err)
	}
	for i := range files {
		name := filepath.Join(dir, fmt.Sprintf("notes-%04d.md", i))
		if err := os.WriteFile(name, []byte("# notes\n"), 0o644); err != nil {
			b.Fatal(err)
		}
	}
	fake.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"snapshot": map[string]any{
			"version": "0.9.4", "protocol": 22,
			"panes": []map[string]any{{"pane_id": "w1:p1", "cwd": proj}},
		}}, ""
	})
	h := NewHub(herdr.New(fake.Socket), herdr.Pong{Version: "0.9.4", Protocol: 22}, nil)
	h.refresh(context.Background())
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		// Change a metadata line, so the next refresh parses the file whole
		// and lists the folder, instead of taking the appended-only path.
		content := strings.Replace(benchRouteMD, "Route bench", fmt.Sprintf("Route bench %d", i), 1)
		if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		h.refresh(context.Background())
	}
}
