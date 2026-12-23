package mcp

import (
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
)

func TestG5ServeEndsOnCanceledContext(t *testing.T) {
	t.Run("idle stdin", func(t *testing.T) {
		s, err := NewServer(nil, Options{Call: (&fake{}).call, Deny: noDeny})
		if err != nil {
			t.Fatal(err)
		}
		inR, inW := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx, inR, io.Discard) }()
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Serve returned %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			_ = inW.Close()
			<-done
			t.Fatal("Serve did not end when its context was cancelled")
		}
		_ = inW.Close()
	})
	t.Run("in-flight call canceled and waited", func(t *testing.T) {
		file := parseFile(t, widgetProto)
		b := &blocker{started: make(chan struct{}, 4), ended: make(chan struct{}, 4)}
		s, err := NewServer([]protoreflect.FileDescriptor{file}, Options{Call: b.call, Deny: noDeny})
		if err != nil {
			t.Fatal(err)
		}
		inR, inW := io.Pipe()
		outR, outW := io.Pipe()
		go func() { _, _ = io.Copy(io.Discard, outR) }()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx, inR, outW) }()
		if _, err := fmt.Fprint(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"+
			`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"widget_get"}}`+"\n"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, b.started, "the call")
		cancel()
		waitFor(t, b.ended, "call cancellation")
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Serve returned %v", err)
			}
		case <-time.After(500 * time.Millisecond):
			_ = inW.Close()
			<-done
			t.Fatal("Serve did not return after cancelling its calls")
		}
		_ = inW.Close()
	})
}
