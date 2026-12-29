package mcp

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
)

const initLine = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}` + "\n"

// drainRig is a server that is asked to drain while its input stays open.
type drainRig struct {
	in    *io.PipeWriter
	lines *bufio.Reader
	drain func()
	done  chan error
	calls atomic.Int32
}

func newDrainRig(t *testing.T, call Caller, out io.Writer, replies io.Reader) *drainRig {
	t.Helper()
	r := &drainRig{done: make(chan error, 1)}
	s, err := NewServer([]protoreflect.FileDescriptor{parseFile(t, widgetProto)}, Options{
		Call: func(ctx context.Context, path string, body []byte) ([]byte, error) {
			r.calls.Add(1)
			return call(ctx, path, body)
		}, Deny: noDeny})
	if err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	drain := make(chan struct{})
	r.in, r.drain = inW, func() { close(drain) }
	if replies != nil {
		r.lines = bufio.NewReader(replies)
	}
	go func() { r.done <- s.ServeUntil(context.Background(), drain, inR, out) }()
	t.Cleanup(func() { _ = inW.Close() })
	return r
}

func (r *drainRig) send(t *testing.T, line string) {
	t.Helper()
	sent := make(chan error, 1)
	go func() { _, err := io.WriteString(r.in, line); sent <- err }()
	select {
	case err := <-sent:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("nobody read %q", line)
	}
}

func (r *drainRig) reply(t *testing.T) string {
	t.Helper()
	line, err := r.lines.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func (r *drainRig) end(t *testing.T) error {
	t.Helper()
	select {
	case err := <-r.done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("the server did not end")
		return nil
	}
}

func TestDrainEndsAnIdleServerWithOpenInput(t *testing.T) {
	r := newDrainRig(t, (&fake{}).call, io.Discard, nil)
	r.drain()
	if err := r.end(t); err != nil {
		t.Fatal(err)
	}
}

// A call that was taken gets its answer, and what comes later gets none, not
// even a ping, which no call has to wait for.
func TestDrainAnswersWhatItTookAndNothingLater(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	outR, outW := io.Pipe()
	r := newDrainRig(t, func(ctx context.Context, _ string, _ []byte) ([]byte, error) {
		close(started)
		select {
		case <-release:
			return []byte(`{}`), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}, outW, outR)
	r.send(t, initLine)
	r.reply(t)
	r.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"widget_get"}}`+"\n")
	<-started
	r.drain()
	select {
	case err := <-r.done:
		t.Fatalf("the server ended with a call still running: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	r.send(t, `{"jsonrpc":"2.0","id":3,"method":"ping"}`+"\n")
	rest := make(chan string, 1)
	go func() { b, _ := io.ReadAll(r.lines); rest <- string(b) }()
	time.Sleep(50 * time.Millisecond)
	close(release)
	if err := r.end(t); err != nil {
		t.Fatal(err)
	}
	_ = outW.Close()
	got := <-rest
	if !strings.Contains(got, `"id":2`) || strings.Contains(got, `"error"`) {
		t.Fatalf("the pending call was not answered: %q", got)
	}
	if strings.Contains(got, `"id":3`) {
		t.Fatalf("a ping after the drain was answered: %q", got)
	}
}

func TestDrainTakesNoLaterCall(t *testing.T) {
	outR, outW := io.Pipe()
	r := newDrainRig(t, (&fake{}).call, outW, outR)
	r.send(t, initLine)
	r.reply(t) // the reader waits for the next message now
	r.drain()
	if err := r.end(t); err != nil {
		t.Fatal(err)
	}
	r.send(t, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"widget_get"}}`+"\n")
	time.Sleep(50 * time.Millisecond)
	if n := r.calls.Load(); n != 0 {
		t.Fatalf("%d calls ran after the end", n)
	}
}

// The serving side is held back here: the drain has begun, and it has not seen
// that yet. What the client sends then changes nothing for the call that was
// taken before.
func TestNothingIsTakenOnceTheDrainHasBegun(t *testing.T) {
	const (
		call   = `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"widget_get"}}` + "\n"
		cancel = `{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":2}}` + "\n"
	)
	for name, late := range map[string]string{"the end of the input": "", "a call": call, "a cancellation": cancel, "all of them": call + cancel} {
		t.Run(name, func(t *testing.T) {
			for range 25 { // two ends at once are taken in any order
				var calls atomic.Int32
				started, release := make(chan struct{}, 2), make(chan struct{})
				s, err := NewServer([]protoreflect.FileDescriptor{parseFile(t, widgetProto)}, Options{
					Call: func(ctx context.Context, _ string, _ []byte) ([]byte, error) {
						calls.Add(1)
						started <- struct{}{}
						select {
						case <-release:
							return []byte(`{}`), nil
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}, Deny: noDeny})
				if err != nil {
					t.Fatal(err)
				}
				in, client := io.Pipe()
				var out bytes.Buffer
				drain := make(chan struct{})
				c := s.connect(context.Background(), drain, in, &out)
				if _, err := io.WriteString(client, initLine+strings.Replace(call, `"id":3`, `"id":2`, 1)); err != nil {
					t.Fatal(err)
				}
				<-started
				close(drain)
				if late != "" {
					if _, err := io.WriteString(client, late); err != nil {
						t.Fatal(err)
					}
				}
				_ = client.Close()
				for deadline := time.Now().Add(10 * time.Second); len(c.ended) == 0; time.Sleep(time.Millisecond) {
					if time.Now().After(deadline) {
						t.Fatal("the reader did not end")
					}
				}
				done := make(chan error, 1)
				go func() { done <- c.finish() }()
				select {
				case err := <-done:
					t.Fatalf("ended with a call still running: %v, %q", err, out.String())
				case <-time.After(2 * time.Millisecond):
				}
				close(release)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				got := out.String()
				if n := calls.Load(); n != 1 || strings.Count(got, `"id":2`) != 1 || strings.Contains(got, `"id":3`) || strings.Contains(got, `"error"`) {
					t.Fatalf("%d calls, output %q", n, got)
				}
			}
		})
	}
}

type brokenOutput struct{}

func (brokenOutput) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

// During the drain the answer of one call cannot be written. The other one is
// not waited for.
func TestDrainEndsWhenNobodyReads(t *testing.T) {
	started, release := make(chan struct{}), make(chan struct{})
	var n atomic.Int32
	r := newDrainRig(t, func(ctx context.Context, _ string, _ []byte) ([]byte, error) {
		first := n.Add(1) == 1
		started <- struct{}{}
		if first {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		<-release
		return []byte(`{}`), nil
	}, &secondWriteFails{}, nil)
	r.send(t, initLine)
	for _, id := range []string{"2", "3"} {
		r.send(t, `{"jsonrpc":"2.0","id":`+id+`,"method":"tools/call","params":{"name":"widget_get"}}`+"\n")
		<-started
	}
	r.drain()
	close(release)
	if err := r.end(t); err == nil {
		t.Fatal("the write error was lost")
	}
}

type secondWriteFails struct{ n atomic.Int32 }

func (w *secondWriteFails) Write(p []byte) (int, error) {
	if w.n.Add(1) > 1 {
		return brokenOutput{}.Write(p)
	}
	return len(p), nil
}

// A call that comes together with the drain is either answered or not taken.
func TestDrainRacesWithCalls(t *testing.T) {
	for i := range 150 {
		r := newDrainRig(t, (&fake{}).call, io.Discard, nil)
		go func() {
			_, _ = io.WriteString(r.in, initLine)
			for id := range 8 {
				_, _ = fmt.Fprintf(r.in, `{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":{"name":"widget_get"}}`+"\n", id+2)
			}
		}()
		time.Sleep(time.Duration(i%5) * 100 * time.Microsecond)
		r.drain()
		if err := r.end(t); err != nil {
			t.Fatal(err)
		}
		_ = r.in.Close()
	}
}
