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
	case <-time.After(10 * time.Second):
		_ = inW.Close()
		t.Fatal("first output write did not happen")
	}
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve returned nil after a write failure")
		}
	case <-time.After(10 * time.Second):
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
	case <-time.After(10 * time.Second):
		_ = inW.Close()
		t.Fatal("response write did not start")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(10 * time.Second):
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

type countingOutput struct {
	mu     sync.Mutex
	writes int
}

func (w *countingOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	return len(p), nil
}

func (w *countingOutput) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

type firstCheckPassed struct {
	passed chan struct{}
	once   sync.Once
}

func (m *firstCheckPassed) MarshalJSON() ([]byte, error) {
	m.once.Do(func() { close(m.passed) })
	return []byte(`"queued"`), nil
}

func TestMCPWriteDropsAnswerQueuedWhenServeReturns(t *testing.T) {
	out := &countingOutput{}
	c := &connection{out: out, calls: map[string]context.CancelFunc{}, served: atomic.Bool{}, broken: make(chan struct{})}
	sig := &firstCheckPassed{passed: make(chan struct{})}
	c.writeMu.Lock()
	done := make(chan struct{})
	go func() {
		c.write(response{ID: []byte(`1`), Result: sig})
		close(done)
	}()
	select {
	case <-sig.passed:
	case <-time.After(10 * time.Second):
		c.writeMu.Unlock()
		t.Fatal("write did not pass the first served check")
	}
	c.served.Store(true)
	c.writeMu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("queued write did not finish")
	}
	if got := out.count(); got != 0 {
		t.Fatalf("queued answer wrote %d times after Serve returned", got)
	}
	c.write(response{ID: []byte(`2`), Result: "late"})
	if got := out.count(); got != 0 {
		t.Fatalf("late answer wrote %d times after Serve returned", got)
	}
}

func TestMCPNoWriteDuringCancelDrain(t *testing.T) {
	file := parseFile(t, widgetProto)
	entered := make(chan struct{})
	canceled := make(chan struct{})
	release := make(chan struct{})
	call := func(ctx context.Context, _ string, _ []byte) ([]byte, error) {
		close(entered)
		<-ctx.Done()
		close(canceled)
		<-release
		return nil, ctx.Err()
	}
	s, err := NewServer([]protoreflect.FileDescriptor{file}, Options{Call: call, Deny: noDeny})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	out := &lateOutput{late: make(chan string, 4)}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, inR, out) }()

	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`+"\n")
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"widget_get"}}`+"\n")
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("tool call did not start")
	}

	cancel()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("tool call was not canceled by Serve")
	}

	// Serve is now draining in c.wg.Wait(); a synchronous ping must not write.
	out.returned.Store(true)
	_, _ = fmt.Fprint(inW, `{"jsonrpc":"2.0","id":9,"method":"ping"}`+"\n")
	select {
	case got := <-out.late:
		close(release)
		<-done
		_ = inW.Close()
		t.Fatalf("reader wrote during cancel drain: %q", got)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Serve: %v", err)
	}
	_ = inW.Close()
}
