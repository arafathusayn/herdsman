package web

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// slowEnd holds back every read after the first one, as a busy machine can.
type slowEnd struct {
	io.ReadCloser
	read bool
}

func (b *slowEnd) Read(p []byte) (int, error) {
	if b.read {
		time.Sleep(50 * time.Millisecond)
	}
	b.read = true
	return b.ReadCloser.Read(p)
}

// The daemon can answer before the forwarding side has looked for the end of
// the request. Answering the browser closes its request body, so that look
// must not touch the body: a failed read there cuts the daemon's reply short.
func TestForwardKeepsAReplyThatBeatsTheEndOfTheRequest(t *testing.T) {
	reply := bytes.Repeat([]byte("y"), 64<<10)
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil || string(got) != "request" {
			t.Errorf("the daemon got %q, %v", got, err)
		}
		_, _ = w.Write(reply[:1024])
		_ = http.NewResponseController(w).Flush()
		time.Sleep(100 * time.Millisecond)
		_, _ = w.Write(reply[1024:])
	}))
	defer daemon.Close()
	forward := newForward(func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "tcp", daemon.Listener.Addr().String())
	})
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = &slowEnd{ReadCloser: r.Body}
		forward.ServeHTTP(w, r)
	}))
	defer front.Close()

	res, err := http.Post(front.URL, "application/json", strings.NewReader("request"))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	got, err := io.ReadAll(res.Body)
	if err != nil || !bytes.Equal(got, reply) {
		t.Fatalf("got %d of %d bytes: %v", len(got), len(reply), err)
	}
}
