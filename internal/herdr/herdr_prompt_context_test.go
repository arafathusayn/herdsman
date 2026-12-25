package herdr

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAgentPromptEndsWithContext(t *testing.T) {
	dir, err := os.MkdirTemp("", "hp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var conns []net.Conn
	accepted := make(chan struct{})
	var once sync.Once
	doneAccept := make(chan struct{})
	go func() {
		defer close(doneAccept)
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			once.Do(func() { close(accepted) })
			conns = append(conns, c)
		}
	}()
	t.Cleanup(func() {
		_ = ln.Close()
		<-doneAccept
		for _, c := range conns {
			_ = c.Close()
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	client := New(sock)
	go func() { done <- client.AgentPrompt(ctx, "pane", "hi") }()
	select {
	case <-accepted:
	case <-time.After(10 * time.Second):
		cancel()
		t.Fatal("AgentPrompt connection was not accepted")
	}
	select {
	case err := <-done:
		cancel()
		t.Fatalf("prompt returned before cancellation: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("prompt error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("AgentPrompt did not end with its context")
	}
}
