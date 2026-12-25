package mcp

import (
	"context"
	"encoding/json"
	"io"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestConnectionCancelAllAndNoNewCall(t *testing.T) {
	file := parseFile(t, widgetProto)
	b := &blocker{started: make(chan struct{}, 4), ended: make(chan struct{}, 4)}
	s, err := NewServer([]protoreflect.FileDescriptor{file}, Options{Call: b.call, Deny: noDeny})
	if err != nil {
		t.Fatal(err)
	}
	tool := s.find("widget_get")
	if tool == nil {
		t.Fatal("widget_get tool missing")
	}
	c := &connection{server: s, ctx: context.Background(), out: io.Discard, broken: make(chan struct{}), calls: map[string]context.CancelFunc{}}
	c.spawn(json.RawMessage("1"), tool, json.RawMessage(`{}`))
	<-b.started
	c.cancelAll()
	select {
	case <-b.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelAll did not cancel the running call")
	}
	c.wg.Wait()
	c.spawn(json.RawMessage("2"), tool, json.RawMessage(`{}`))
	c.callsMu.Lock()
	n := len(c.calls)
	c.callsMu.Unlock()
	if n != 0 {
		t.Fatalf("spawn after cancelAll registered %d calls", n)
	}
	select {
	case <-b.started:
		select {
		case <-b.ended:
		default:
		}
		t.Fatalf("a call started after cancelAll")
	default:
	}
}
