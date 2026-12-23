package mcp

import (
	"context"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
)

type lateOutput struct {
	returned atomic.Bool
	late     chan string
}

func (w *lateOutput) Write(p []byte) (int, error) {
	if w.returned.Load() {
		select {
		case w.late <- string(p):
		default:
		}
	}
	return len(p), nil
}

func TestMCPNoWriteAfterServeReturns(t *testing.T) {
	s, err := NewServer(nil, Options{Call: (&fake{}).call, Deny: noDeny})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	out := &lateOutput{late: make(chan string, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, inR, out) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	out.returned.Store(true)
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":9,"method":"ping"}`+"\n")
	select {
	case got := <-out.late:
		t.Fatalf("reader wrote to out after Serve returned: %q", got)
	case <-time.After(300 * time.Millisecond):
	}
	_ = inW.Close()
}

type failFirstOutput struct {
	failed chan struct{}
	once   sync.Once
	late   atomic.Int32
	served atomic.Bool
}

func (w *failFirstOutput) Write(p []byte) (int, error) {
	if w.served.Load() {
		w.late.Add(1)
	}
	var err error
	w.once.Do(func() { close(w.failed); err = io.ErrClosedPipe })
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func TestMCPReaderIgnoresLinesAfterServeReturns(t *testing.T) {
	file := parseFile(t, widgetProto)
	f := &fake{}
	s, err := NewServer([]protoreflect.FileDescriptor{file}, Options{Call: f.call, Deny: noDeny})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	out := &failFirstOutput{failed: make(chan struct{})}
	done := make(chan error, 1)
	go func() { done <- s.Serve(context.Background(), inR, out) }()
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	select {
	case <-out.failed:
	case <-time.After(500 * time.Millisecond):
		_ = inW.Close()
		t.Fatal("first output write did not happen")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after a write failure")
		}
	case <-time.After(500 * time.Millisecond):
		_ = inW.Close()
		t.Fatal("Serve did not return on broken pipe")
	}
	out.served.Store(true)
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":2,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n"+
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"widget_get"}}`+"\n")
	time.Sleep(200 * time.Millisecond)
	if n := f.calls(); n != 0 {
		t.Fatalf("reader handled %d calls after Serve returned", n)
	}
	if n := out.late.Load(); n != 0 {
		t.Fatalf("reader wrote %d times after Serve returned", n)
	}
	_ = inW.Close()
}

func TestMCPSpawnWaitGroupRace(t *testing.T) {
	file := parseFile(t, widgetProto)
	for iter := 0; iter < 150; iter++ {
		s, err := NewServer([]protoreflect.FileDescriptor{file}, Options{Call: (&fake{}).call, Deny: noDeny})
		if err != nil {
			t.Fatal(err)
		}
		inR, inW := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- s.Serve(ctx, inR, io.Discard) }()
		go func() {
			_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
			for i := 1; i <= 8; i++ {
				_, _ = fmt.Fprintf(inW, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"widget_get"}}`+"\n", i)
			}
		}()
		time.Sleep(time.Duration(iter%5) * 100 * time.Microsecond)
		cancel()
		<-done
		_ = inW.Close()
	}
}

type blockingOutput struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
	writes  atomic.Int32
}

func (w *blockingOutput) Write(p []byte) (int, error) {
	w.writes.Add(1)
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return len(p), nil
}

func TestMCPBlockedOutputCancelReturnsAndDropsLaterWrites(t *testing.T) {
	s, err := NewServer(nil, Options{Call: (&fake{}).call, Deny: noDeny})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	out := &blockingOutput{entered: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, inR, out) }()
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":1,"method":"ping"}`+"\n")
	select {
	case <-out.entered:
	case <-time.After(500 * time.Millisecond):
		_ = inW.Close()
		t.Fatal("response write did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		close(out.release)
		_ = inW.Close()
		<-done
		t.Fatal("Serve waited for a blocked output write")
	}
	close(out.release)
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":2,"method":"ping"}`+"\n")
	time.Sleep(150 * time.Millisecond)
	if got := out.writes.Load(); got != 1 {
		t.Fatalf("output writes = %d, want only the write already in flight", got)
	}
	_ = inW.Close()
}
