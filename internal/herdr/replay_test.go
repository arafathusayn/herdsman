package herdr

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr/apischema"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
)

type transcriptLine struct {
	Connection int             `json:"connection"`
	Direction  string          `json:"direction"`
	Message    json.RawMessage `json:"message"`
}

type recordedResponse struct {
	id       string
	result   json.RawMessage
	errorRaw json.RawMessage
}

type recordedExchange struct {
	method   string
	params   any
	result   json.RawMessage
	errorRaw json.RawMessage
	events   []Event
	eventRaw []json.RawMessage
}

type connTranscript struct {
	requests  []*request
	responses map[string]*recordedResponse
	events    []Event
	eventRaw  []json.RawMessage
}

func readTranscript(t *testing.T, schema *apischema.Schema) (lines []transcriptLine, exchanges []recordedExchange) {
	t.Helper()
	data, err := os.ReadFile("testdata/replay-0.9.5.ndjson")
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, banned := range []string{"/home/", "/Users/", "tfr", "hpin-cap"} {
		if strings.Contains(text, banned) {
			t.Errorf("committed transcript contains unscrubbed %q", banned)
		}
	}
	if regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`).MatchString(text) {
		t.Error("committed transcript contains a UUID shape")
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 1<<20), 4<<20)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var row transcriptLine
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			t.Fatalf("line %d: %v", lineNo, err)
		}
		if row.Connection <= 0 || (row.Direction != "client" && row.Direction != "server") || len(row.Message) == 0 {
			t.Fatalf("line %d: bad envelope %+v", lineNo, row)
		}
		lines = append(lines, row)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if len(lines) == 0 {
		t.Fatal("transcript is empty")
	}

	conns := map[int]*connTranscript{}
	conn := func(id int) *connTranscript {
		c := conns[id]
		if c == nil {
			c = &connTranscript{responses: map[string]*recordedResponse{}}
			conns[id] = c
		}
		return c
	}
	var reqOrder []request
	var reqConn []int
	eventKinds := map[string]int{}
	reqMethodByID := map[string]string{}

	for i, row := range lines {
		lineNo := i + 1
		switch row.Direction {
		case "client":
			if err := schema.Validate("request", row.Message); err != nil {
				t.Fatalf("line %d request schema: %v\n%s", lineNo, err, row.Message)
			}
			var req request
			if err := json.Unmarshal(row.Message, &req); err != nil {
				t.Fatalf("line %d client request type: %v", lineNo, err)
			}
			if req.ID == "" || req.Method == "" {
				t.Fatalf("line %d: request id=%q method=%q", lineNo, req.ID, req.Method)
			}
			if _, dup := reqMethodByID[req.ID]; dup {
				t.Fatalf("line %d: duplicate request id %q", lineNo, req.ID)
			}
			reqMethodByID[req.ID] = req.Method
			c := conn(row.Connection)
			c.requests = append(c.requests, &req)
			reqOrder = append(reqOrder, req)
			reqConn = append(reqConn, row.Connection)
		case "server":
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(row.Message, &keys); err != nil {
				t.Fatalf("line %d server message: %v", lineNo, err)
			}
			if _, ok := keys["event"]; ok {
				if err := schema.Validate("subscription_event", row.Message); err != nil {
					t.Fatalf("line %d event schema: %v\n%s", lineNo, err, row.Message)
				}
				var ev Event
				if err := json.Unmarshal(row.Message, &ev); err != nil {
					t.Fatalf("line %d client event type: %v", lineNo, err)
				}
				if ev.Event == "" || !json.Valid(ev.Data) {
					t.Fatalf("line %d: bad event %+v", lineNo, ev)
				}
				var dataObj map[string]json.RawMessage
				if err := json.Unmarshal(ev.Data, &dataObj); err != nil || dataObj == nil {
					t.Fatalf("line %d: event data is not an object: %s", lineNo, ev.Data)
				}
				eventKinds[ev.Event]++
				c := conn(row.Connection)
				c.events = append(c.events, ev)
				c.eventRaw = append(c.eventRaw, append(json.RawMessage(nil), row.Message...))
				continue
			}
			_, hasError := keys["error"]
			_, hasResult := keys["result"]
			switch {
			case hasError:
				if err := schema.Validate("error_response", row.Message); err != nil {
					t.Fatalf("line %d error schema: %v\n%s", lineNo, err, row.Message)
				}
			case hasResult:
				if err := schema.Validate("success_response", row.Message); err != nil {
					t.Fatalf("line %d success schema: %v\n%s", lineNo, err, row.Message)
				}
			default:
				t.Fatalf("line %d: server line has neither result, error nor event: %s", lineNo, row.Message)
			}
			var resp response
			if err := json.Unmarshal(row.Message, &resp); err != nil {
				t.Fatalf("line %d client response type: %v", lineNo, err)
			}
			if resp.ID == "" {
				t.Fatalf("line %d: response has no id", lineNo)
			}
			if hasError {
				if resp.Error == nil || resp.Error.Code == "" {
					t.Fatalf("line %d: bad error response %+v", lineNo, resp)
				}
			} else if len(resp.Result) == 0 || resp.Error != nil {
				t.Fatalf("line %d: bad success response %+v", lineNo, resp)
			}
			rec := &recordedResponse{id: resp.ID, result: resp.Result}
			if hasError {
				rec.errorRaw = append(json.RawMessage(nil), keys["error"]...)
			}
			c := conn(row.Connection)
			if _, dup := c.responses[resp.ID]; dup {
				t.Fatalf("line %d: duplicate response id %q", lineNo, resp.ID)
			}
			c.responses[resp.ID] = rec
		}
	}

	for kind, count := range eventKinds {
		if count == 0 {
			t.Fatalf("no %s events", kind)
		}
	}
	for _, kind := range []string{"pane.output_matched", "pane.scroll_changed", "pane.agent_status_changed"} {
		if eventKinds[kind] == 0 {
			t.Errorf("transcript has no %s event; kinds=%v", kind, eventKinds)
		}
	}

	for i := range reqOrder {
		req := &reqOrder[i]
		c := conn(reqConn[i])
		resp := c.responses[req.ID]
		if resp == nil {
			t.Fatalf("request %q (%s) has no response", req.ID, req.Method)
		}
		delete(c.responses, req.ID)
		if req.Method == "events.subscribe" {
			if len(c.events) == 0 {
				t.Fatalf("subscribe %q captured no events", req.ID)
			}
			ex := recordedExchange{method: req.Method, params: req.Params, result: resp.result, errorRaw: resp.errorRaw,
				events: append([]Event(nil), c.events...), eventRaw: append([]json.RawMessage(nil), c.eventRaw...)}
			exchanges = append(exchanges, ex)
			continue
		}
		if len(c.events) != 0 {
			t.Fatalf("connection %d carried events without a subscription", reqConn[i])
		}
		if len(resp.errorRaw) > 0 {
			exchanges = append(exchanges, recordedExchange{method: req.Method, params: req.Params, errorRaw: resp.errorRaw})
			continue
		}
		decodeResult(t, req.Method, resp.result)
		exchanges = append(exchanges, recordedExchange{method: req.Method, params: req.Params, result: resp.result})
	}
	for id, c := range conns {
		if len(c.responses) != 0 {
			t.Errorf("connection %d has unmatched responses (%d)", id, len(c.responses))
		}
	}
	return lines, exchanges
}

func decodeResult(t *testing.T, method string, raw json.RawMessage) {
	t.Helper()
	fail := func(err error, out any) {
		t.Fatalf("%s result does not decode into client types: %v\n%s", method, err, raw)
	}
	switch method {
	case "ping":
		var out Pong
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Version == "" || out.Protocol == 0 {
			t.Fatalf("ping result = %+v", out)
		}
	case "session.snapshot":
		var out struct {
			Snapshot Snapshot `json:"snapshot"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Snapshot.Version == "" || out.Snapshot.Protocol == 0 {
			t.Fatalf("snapshot = %+v", out.Snapshot)
		}
	case "pane.get", "pane.scroll":
		var out struct {
			Type string `json:"type"`
			Pane Pane   `json:"pane"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Type != "pane_info" || out.Pane.ID == "" || out.Pane.TerminalID == "" {
			t.Fatalf("%s result = %+v", method, out)
		}
	case "pane.read":
		var out struct {
			Read PaneRead `json:"read"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Read.PaneID == "" {
			t.Fatalf("pane.read result = %+v", out)
		}
	case "pane.list":
		var out struct {
			Type  string `json:"type"`
			Panes []Pane `json:"panes"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Type != "pane_list" || len(out.Panes) == 0 || out.Panes[0].ID == "" {
			t.Fatalf("pane.list result = %+v", out)
		}
	case "agent.list":
		var out struct {
			Type   string  `json:"type"`
			Agents []Agent `json:"agents"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Type != "agent_list" {
			t.Fatalf("agent.list result = %+v", out)
		}
	case "workspace.create":
		var out struct {
			Type      string    `json:"type"`
			Workspace Workspace `json:"workspace"`
			Tab       Tab       `json:"tab"`
			RootPane  Pane      `json:"root_pane"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Type != "workspace_created" || out.Workspace.ID == "" || out.Tab.ID == "" || out.RootPane.ID == "" {
			t.Fatalf("workspace.create result = %+v", out)
		}
	case "events.subscribe":
		var out struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Type != "subscription_started" {
			t.Fatalf("events.subscribe result = %+v", out)
		}
	case "pane.send_text", "pane.send_keys", "pane.report_agent":
		var out struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			fail(err, out)
		}
		if out.Type != "ok" {
			t.Fatalf("%s result = %+v", method, out)
		}
	default:
		t.Fatalf("transcript uses method %q with no client result type", method)
	}
}

func jsonEqual(a, b []byte) bool {
	decode := func(data []byte) (any, error) {
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		return v, nil
	}
	av, err := decode(a)
	if err != nil {
		return false
	}
	bv, err := decode(b)
	if err != nil {
		return false
	}
	return reflect.DeepEqual(av, bv)
}

type replayQueues struct {
	mu         sync.Mutex
	queues     map[string][]recordedExchange
	mismatches []string
}

func (q *replayQueues) answer(reqID, method string, params json.RawMessage) ([]byte, [][]byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	exs := q.queues[method]
	if len(exs) == 0 {
		q.mismatches = append(q.mismatches, fmt.Sprintf("unexpected %s request", method))
		errObj, _ := json.Marshal(map[string]string{"code": "unknown_method", "message": method})
		line, _ := json.Marshal(map[string]json.RawMessage{
			"id":    mustJSON(reqID),
			"error": errObj,
		})
		return line, nil
	}
	ex := exs[0]
	q.queues[method] = exs[1:]
	wantParams, err := json.Marshal(ex.params)
	if err != nil {
		q.mismatches = append(q.mismatches, fmt.Sprintf("%s params: %v", method, err))
	} else if !jsonEqual(params, wantParams) {
		q.mismatches = append(q.mismatches, fmt.Sprintf("%s params differ: got %s want %s", method, params, wantParams))
	}
	reply := map[string]json.RawMessage{"id": mustJSON(reqID)}
	if len(ex.result) > 0 {
		reply["result"] = ex.result
	} else {
		reply["error"] = ex.errorRaw
	}
	line, err := json.Marshal(reply)
	if err != nil {
		q.mismatches = append(q.mismatches, fmt.Sprintf("%s reply: %v", method, err))
		return []byte(`{"id":"","error":{"code":"internal_error","message":"replay"}}`), nil
	}
	events := make([][]byte, len(ex.eventRaw))
	for i, ev := range ex.eventRaw {
		events[i] = ev
	}
	return line, events
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestReplayCapturedTrafficThroughFakeSocket(t *testing.T) {
	golden, err := os.ReadFile("testdata/herdr-schema.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	schema, err := apischema.Load(golden)
	if err != nil {
		t.Fatal(err)
	}
	lines, exchanges := readTranscript(t, schema)
	if len(lines) == 0 || len(exchanges) == 0 {
		t.Fatal("empty transcript")
	}
	queue := &replayQueues{queues: map[string][]recordedExchange{}}
	for _, ex := range exchanges {
		queue.queues[ex.method] = append(queue.queues[ex.method], ex)
	}
	srv := herdrtest.Start(t)
	srv.HandleRaw(queue.answer)
	client := New(srv.Socket)
	ctx := context.Background()

	for i, ex := range exchanges {
		switch ex.method {
		case "events.subscribe":
			paramBytes, err := json.Marshal(ex.params)
			if err != nil {
				t.Fatal(err)
			}
			var subParams struct {
				Subscriptions []map[string]any `json:"subscriptions"`
			}
			if err := json.Unmarshal(paramBytes, &subParams); err != nil {
				t.Fatalf("exchange %d subscribe params: %v", i, err)
			}
			subCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			ready := make(chan struct{})
			done := make(chan struct{}, len(ex.events))
			finished := make(chan error, 1)
			var gotMu sync.Mutex
			var got []Event
			go func() {
				err := client.SubscribeReady(subCtx, subParams.Subscriptions,
					func() { close(ready) },
					func(ev Event) {
						gotMu.Lock()
						got = append(got, ev)
						gotMu.Unlock()
						done <- struct{}{}
					})
				finished <- err
			}()
			select {
			case <-ready:
			case <-time.After(2 * time.Second):
				t.Fatal("subscribe was not acknowledged")
			}
			for j := range ex.events {
				select {
				case <-done:
				case <-time.After(2 * time.Second):
					t.Fatalf("event %d of %d was not delivered", j, len(ex.events))
				}
			}
			cancel()
			select {
			case err := <-finished:
				if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("subscribe ended with %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("subscribe did not stop after cancel")
			}
			gotMu.Lock()
			if len(got) != len(ex.events) {
				t.Fatalf("got %d events, want %d", len(got), len(ex.events))
			}
			for j, want := range ex.events {
				if got[j].Event != want.Event || !jsonEqual(got[j].Data, want.Data) {
					t.Fatalf("event %d = %q %s, want %q %s", j, got[j].Event, got[j].Data, want.Event, want.Data)
				}
			}
			gotMu.Unlock()
		default:
			var got json.RawMessage
			err := client.Call(ctx, ex.method, ex.params, &got)
			if len(ex.errorRaw) > 0 {
				var want Error
				if uerr := json.Unmarshal(ex.errorRaw, &want); uerr != nil {
					t.Fatalf("%s recorded error: %v", ex.method, uerr)
				}
				var he *Error
				if !errors.As(err, &he) || he.Code != want.Code || he.Message != want.Message {
					t.Fatalf("%s error = %v, want %+v", ex.method, err, want)
				}
			} else {
				if err != nil {
					t.Fatalf("%s: %v", ex.method, err)
				}
				if !jsonEqual(got, ex.result) {
					t.Fatalf("%s result = %s, want %s", ex.method, got, ex.result)
				}
			}
		}
	}

	queue.mu.Lock()
	defer queue.mu.Unlock()
	if len(queue.mismatches) != 0 {
		t.Fatalf("replay mismatches: %v", queue.mismatches)
	}
	for method, exs := range queue.queues {
		if len(exs) != 0 {
			t.Errorf("%s has %d unconsumed exchanges", method, len(exs))
		}
	}
}
