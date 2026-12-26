package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
)

// readOnly shows one pane and offers nothing else.
type readOnly struct{}

func (readOnly) Snapshot(context.Context) (herdr.Snapshot, error) {
	return herdr.Snapshot{Panes: []herdr.Pane{{ID: "t81"}}, Agents: []herdr.Agent{{PaneID: "t81"}}}, nil
}

func (readOnly) ReadPane(_ context.Context, id string, _ herdr.ReadOptions) (herdr.PaneRead, error) {
	return herdr.PaneRead{PaneID: id, Text: "hello"}, nil
}

// A backend that can only be read is shown, and every way to change something
// is refused by the server itself: an old app could still ask.
func TestAReadOnlyBackendIsShownAndRefusesChanges(t *testing.T) {
	hub := NewHub(readOnly{}, herdr.Pong{}, nil)
	queue := NewQueue(readOnly{}, hub)
	srv := NewServer(readOnly{}, hub, queue, Config{})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	go hub.Run(ctx)
	go queue.Run(ctx)
	if st := hub.Current(); len(st.Snapshot.Panes) != 1 || st.Error != "" {
		t.Fatalf("state %+v", st)
	}

	read := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/pane/t81", nil)
	read.SetPathValue("id", "t81")
	w := httptest.NewRecorder()
	srv.pane(w, read)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "hello") {
		t.Errorf("read: %d %s", w.Code, w.Body)
	}

	for body, handler := range map[string]http.HandlerFunc{
		`{"type":"prompt","pane":"t81","text":"x"}`:           srv.action,
		`{"type":"input","pane":"t81","text":"x"}`:            srv.action,
		`{"type":"keys","pane":"t81","keys":["enter"]}`:       srv.action,
		`{"type":"scroll","pane":"t81","lines":3}`:            srv.action,
		`{"type":"close","pane":"t81","force":true}`:          srv.action,
		`{"type":"start","pane":"t81","kind":"claude"}`:       srv.action,
		`{"role":"orchestrator","route_name":"r","kind":"x"}`: srv.createRoute,
	} {
		w := httptest.NewRecorder()
		handler(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(body)))
		var res struct{ Code, Error string }
		if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil || w.Code != http.StatusForbidden || res.Code != codeReadOnly || res.Error == "" {
			t.Errorf("%s: %d %s", body, w.Code, w.Body)
		}
	}
}
