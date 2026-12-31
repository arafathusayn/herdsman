package receiver_test

import (
	"bytes"
	"compress/gzip"
	"encoding/hex"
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

// good is the session of the secret "good", which is the only one that sink knows.
var good = usage.KeyOf("good")

// sink answers with what it was told to.
type sink struct {
	got    []string
	answer error
}

func (s *sink) Known(id usage.SessionKey) bool { return id == good }
func (s *sink) Line(_ usage.SessionKey, raw []byte) error {
	s.got = append(s.got, fmt.Sprintf("line %d", len(raw)))
	if s.answer != nil && s.answer.Error() == "panic" {
		panic("a fault")
	}
	return s.answer
}

func (s *sink) Metrics(_ usage.SessionKey, raw []byte) error {
	s.got = append(s.got, fmt.Sprintf("metrics %d", len(raw)))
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
		{"a line", "POST", "/line", "{}", nil, nil, 200, "line 2"},
		{"metrics", "POST", "/v1/metrics", "{}", json, nil, 200, "metrics 2"},
		{"packed", "POST", "/v1/metrics", packed(100), map[string]string{"Content-Type": "application/json", "Content-Encoding": "gzip"}, nil, 200, "metrics 100"},
		{"the largest", "POST", "/line", strings.Repeat("x", receiver.MaxBody), nil, nil, 200, fmt.Sprintf("line %d", receiver.MaxBody)},
		{"too large", "POST", "/line", strings.Repeat("x", receiver.MaxBody+1), nil, nil, 413, ""},
		{"too large unpacked", "POST", "/line", packed(receiver.MaxBody + 1), map[string]string{"Content-Encoding": "gzip"}, nil, 413, ""},
		{"not gzip", "POST", "/line", "{}", map[string]string{"Content-Encoding": "gzip"}, nil, 400, ""},
		{"another packing", "POST", "/line", "{}", map[string]string{"Content-Encoding": "br"}, nil, 415, ""},
		{"protobuf", "POST", "/v1/metrics", "x", map[string]string{"Content-Type": "application/x-protobuf"}, nil, 415, ""},
		{"an unknown secret", "POST", "/line", "{}", map[string]string{receiver.SessionHeader: "bad"}, nil, 404, ""},
		{"an unknown secret, GET", "GET", "/line", "", map[string]string{receiver.SessionHeader: "bad"}, nil, 404, ""},
		{"the name of a session", "POST", "/line", "{}", map[string]string{receiver.SessionHeader: hex.EncodeToString(good[:])}, nil, 404, ""},
		{"no secret", "POST", "/line", "{}", map[string]string{receiver.SessionHeader: ""}, nil, 404, ""},
		{"another path", "POST", "/v1/logs", "{}", json, nil, 404, ""},
		{"GET", "GET", "/line", "", nil, nil, 405, ""},
		{"a web page", "POST", "/line", "{}", map[string]string{"Origin": "null"}, nil, 403, ""},
		{"malformed", "POST", "/line", "{}", nil, &usage.BadMessageError{Err: errors.New("no")}, 400, "line 2"},
		{"it ended", "POST", "/line", "{}", nil, usage.ErrUnknown, 404, "line 2"},
		{"no store", "POST", "/line", "{}", nil, errors.New("disk"), 503, "line 2"},
		{"not known yet", "POST", "/line", "{}", nil, usage.ErrWaiting, 503, "line 2"},
		{"a fault", "POST", "/line", "{}", nil, errors.New("panic"), 500, "line 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, logged := &sink{answer: c.answer}, ""
			h := receiver.Handler(s, func(format string, args ...any) { logged += fmt.Sprintf(format, args...) })
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			req.Header.Set(receiver.SessionHeader, "good")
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

// Two sessions in one request, or none, belong to nobody.
func TestExactlyOneSecret(t *testing.T) {
	for _, secrets := range [][]string{nil, {"good", "good"}, {"good", "bad"}} {
		s := &sink{}
		req := httptest.NewRequest("POST", receiver.LinePath, strings.NewReader("{}"))
		req.Header[receiver.SessionHeader] = secrets
		w := httptest.NewRecorder()
		receiver.Handler(s, t.Logf).ServeHTTP(w, req)
		if w.Code != http.StatusNotFound || len(s.got) != 0 {
			t.Errorf("%q: %d, %q", secrets, w.Code, s.got)
		}
	}
}

// post sends a line of the session good.
func post(address string) (*http.Response, error) {
	req, err := http.NewRequest(http.MethodPost, address, strings.NewReader("{}"))
	if err != nil {
		return nil, err
	}
	req.Header.Set(receiver.SessionHeader, "good")
	return http.DefaultClient.Do(req)
}

func TestListenOnlyOnThisMachineAndOnlyOnce(t *testing.T) {
	s, err := receiver.Listen(0, &sink{}, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	address := fmt.Sprintf("http://%s:%d%s", receiver.Host, s.Port(), receiver.LinePath)
	res, err := post(address)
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
	if res, err := post(address); err == nil {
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
		if res, err := post(fmt.Sprintf("http://%s:%d%s", receiver.Host, s.Port(), receiver.LinePath)); err == nil {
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

func (s *slowSink) Line(usage.SessionKey, []byte) error {
	close(s.inside)
	<-s.release
	return nil
}

// The port is free when Close returns, also when the server had no time to begin.
func TestAPortIsFreeAfterClose(t *testing.T) {
	first, err := receiver.Listen(0, nil, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	port := first.Port()
	_ = first.Close()
	for range 200 {
		s, err := receiver.Listen(port, nil, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		_ = s.Close()
	}
}
