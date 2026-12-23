package route

import (
	"context"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
)

// A pane that cannot be read may be the caller's own, so only a pane that is
// gone may be left out of the search.
func TestAPaneThatCannotBeReadStopsTheTerminalSearch(t *testing.T) {
	srv := herdrtest.Start(t)
	srv.Handle("session.snapshot", func(map[string]any) (any, string) {
		return map[string]any{"snapshot": map[string]any{
			"version": "0.0.0", "protocol": 1,
			"panes": []map[string]any{{"pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1"}},
		}}, ""
	})
	c := herdr.New(srv.Socket)
	code := ""
	srv.Handle("pane.process_info", func(map[string]any) (any, string) { return nil, code })
	for _, code = range []string{"internal_error", "timeout"} {
		if _, err := paneOfTerminal(context.Background(), c, "/dev/ttys1"); err == nil || !strings.Contains(err.Error(), "w1:p1") {
			t.Errorf("%s: err = %v", code, err)
		}
	}
	code = "pane_not_found"
	if pane, err := paneOfTerminal(context.Background(), c, "/dev/ttys1"); err != nil || pane != "" {
		t.Errorf("a pane that closed: %q %v", pane, err)
	}
}
