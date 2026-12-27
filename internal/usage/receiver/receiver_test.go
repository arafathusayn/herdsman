package receiver_test

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
)

// sink knows one secret and answers with what it was told to.
type sink struct {
	got    []string
	answer error
}

func (s *sink) Known(secret string) bool { return secret == "good" }
func (s *sink) Line(secret string, raw []byte) error {
	s.got = append(s.got, fmt.Sprintf("line %s %d", secret, len(raw)))
	if s.answer != nil && s.answer.Error() == "panic" {
		panic(secret)
	}
	return s.answer
}

func (s *sink) Metrics(secret string, raw []byte) error {
	s.got = append(s.got, fmt.Sprintf("metrics %s %d", secret, len(raw)))
	return s.answer
}

func packed(n int) string {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, _ = z.Write(make([]byte, n))
	_ = z.Close()
	return b.String()
}

func TestRequests(t *testing.T) {
	json := map[string]string{"Content-Type": "application/json; charset=utf-8"}
	for _, c := range []struct {
		name, method, path, body string
		header                   map[string]string
		answer                   error
		status                   int
		got                      string
	}{
		{"a line", "POST", "/u/good/line", "{}", nil, nil, 200, "line good 2"},
		{"metrics", "POST", "/u/good/v1/metrics", "{}", json, nil, 200, "metrics good 2"},
		{"packed", "POST", "/u/good/v1/metrics", packed(100), map[string]string{"Content-Type": "application/json", "Content-Encoding": "gzip"}, nil, 200, "metrics good 100"},
		{"the largest", "POST", "/u/good/line", strings.Repeat("x", receiver.MaxBody), nil, nil, 200, fmt.Sprintf("line good %d", receiver.MaxBody)},
		{"too large", "POST", "/u/good/line", strings.Repeat("x", receiver.MaxBody+1), nil, nil, 413, ""},
		{"too large unpacked", "POST", "/u/good/line", packed(receiver.MaxBody + 1), map[string]string{"Content-Encoding": "gzip"}, nil, 413, ""},
		{"not gzip", "POST", "/u/good/line", "{}", map[string]string{"Content-Encoding": "gzip"}, nil, 400, ""},
		{"another packing", "POST", "/u/good/line", "{}", map[string]string{"Content-Encoding": "br"}, nil, 415, ""},
		{"protobuf", "POST", "/u/good/v1/metrics", "x", map[string]string{"Content-Type": "application/x-protobuf"}, nil, 415, ""},
		{"an unknown secret", "POST", "/u/bad/line", "{}", nil, nil, 404, ""},
		{"an unknown secret, GET", "GET", "/u/bad/line", "", nil, nil, 404, ""},
		{"no secret", "POST", "/line", "{}", nil, nil, 404, ""},
		{"another path", "POST", "/u/good/v1/logs", "{}", json, nil, 404, ""},
		{"GET", "GET", "/u/good/line", "", nil, nil, 405, ""},
		{"a web page", "POST", "/u/good/line", "{}", map[string]string{"Origin": "null"}, nil, 403, ""},
		{"malformed", "POST", "/u/good/line", "{}", nil, &usage.BadMessageError{Err: errors.New("no")}, 400, "line good 2"},
		{"it ended", "POST", "/u/good/line", "{}", nil, usage.ErrUnknown, 404, "line good 2"},
		{"no store", "POST", "/u/good/line", "{}", nil, errors.New("disk"), 503, "line good 2"},
		{"a fault", "POST", "/u/good/line", "{}", nil, errors.New("panic"), 500, "line good 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, logged := &sink{answer: c.answer}, ""
			h := receiver.Handler(s, func(format string, args ...any) { logged += fmt.Sprintf(format, args...) })
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if got := strings.Join(s.got, ";"); w.Code != c.status || got != c.got {
				t.Errorf("status %d, passed on %q", w.Code, got)
			}
			if strings.Contains(logged, "good") || strings.Contains(w.Body.String(), "good") {
				t.Errorf("the address got out: %q, %q", logged, w.Body)
			}
		})
	}
}

func TestListenOnlyOnThisMachineAndOnlyOnce(t *testing.T) {
	s, err := receiver.Listen(0, &sink{}, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("http://%s:%d/u/good/line", receiver.Host, s.Port())
	res, err := http.Post(address, "application/json", strings.NewReader("{}"))
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("%v, %v", res, err)
	}
	_ = res.Body.Close()
	if second, err := receiver.Listen(s.Port(), &sink{}, t.Logf); err == nil {
		_ = second.Close()
		t.Error("a port that is taken was opened")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if res, err := http.Post(address, "application/json", nil); err == nil {
		_ = res.Body.Close()
		t.Error("it still answers")
	}
}

func TestCloseLeavesNoRequestBehind(t *testing.T) {
	blocked := &slowSink{inside: make(chan struct{}), release: make(chan struct{})}
	s, err := receiver.Listen(0, blocked, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if res, err := http.Post(fmt.Sprintf("http://%s:%d/u/good/line", receiver.Host, s.Port()), "application/json", strings.NewReader("{}")); err == nil {
			_ = res.Body.Close()
		}
	}()
	<-blocked.inside
	closed := make(chan struct{})
	go func() { _ = s.Close(); close(closed) }()
	select {
	case <-closed:
		t.Error("closed while a request was being answered")
	case <-time.After(1200 * time.Millisecond): // longer than the wait for an orderly end
	}
	close(blocked.release)
	<-closed
}

type slowSink struct {
	sink
	inside, release chan struct{}
}

func (s *slowSink) Line(string, []byte) error {
	close(s.inside)
	<-s.release
	return nil
}
