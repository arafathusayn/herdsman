package otlphttp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage"
)

const token = "s3cret-token"

func export(t *testing.T, endpoint string) (int, error) {
	t.Helper()
	e, err := New(endpoint, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := e.Export(t.Context(), token, []usage.Event{{ID: "a", Name: usage.EventActive}})
	return answer.Status, err
}

func TestARequestHasTheFactsAndNoBody(t *testing.T) {
	var body map[string]any
	var header http.Header
	var path string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		header, path = r.Header, r.URL.Path
	}))
	defer server.Close()
	e, err := New(server.URL+"/", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Export(t.Context(), token, []usage.Event{{ID: "a1", Name: usage.EventLimit, Time: time.Unix(5, 0), Attributes: map[string]any{
		"event.id": "another", "service": "claude", "limit.used_percent": 42.0, "limit.window_seconds": int64(18000), "tokens.complete": true,
	}}}); err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal([]byte(`{"resourceLogs":[{"resource":{"attributes":[{"key":"service.name","value":{"stringValue":"herdsman"}}]},
		"scopeLogs":[{"scope":{"name":"herdsman"},"logRecords":[{"timeUnixNano":"5000000000","eventName":"herdsman.usage.limit","attributes":[
			{"key":"event.id","value":{"stringValue":"a1"}},
			{"key":"limit.used_percent","value":{"doubleValue":42}},
			{"key":"limit.window_seconds","value":{"intValue":"18000"}},
			{"key":"service","value":{"stringValue":"claude"}},
			{"key":"tokens.complete","value":{"boolValue":true}}]}]}]}]}`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body %v\nwant %v", body, want)
	}
	if path != "/v1/logs" || header.Get("Authorization") != "Bearer "+token || header.Get("Content-Type") != "application/json" {
		t.Errorf("path %s, header %v", path, header)
	}
}

func TestOnlyASafeAddressIsTaken(t *testing.T) {
	for _, bad := range []string{"", "http://collector.example.org", "ftp://127.0.0.1", "https://user:pass@collector.example.org"} {
		if _, err := New(bad, time.Now); err == nil || strings.Contains(err.Error(), "example.org") || strings.Contains(err.Error(), "pass") {
			t.Errorf("%q: %v", bad, err)
		}
	}
	for _, good := range []string{"https://collector.example.org", "http://127.0.0.1:4318", "http://[::1]:4318"} {
		if _, err := New(good, time.Now); err != nil {
			t.Errorf("%q: %v", good, err)
		}
	}
}

func TestNoErrorNamesTheAddressOrTheToken(t *testing.T) {
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	untrusted := httptest.NewTLSServer(http.NotFoundHandler())
	defer untrusted.Close()
	cutOff := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if c, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = c.Close()
		}
	}))
	defer cutOff.Close()
	for want, endpoint := range map[string]string{
		"refuses the connection": closed.URL,
		"certificate":            untrusted.URL,
		"connection":             cutOff.URL,
	} {
		_, err := export(t, endpoint)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "127.0.0.1") || strings.Contains(err.Error(), token) {
			t.Errorf("%s: %v", want, err)
		}
	}
	unknown := &net.OpError{Op: "dial", Err: &net.DNSError{Name: "collector.example.org", IsNotFound: true}}
	if err := noAnswer(unknown); !strings.Contains(err.Error(), "name is not known") || strings.Contains(err.Error(), "example.org") {
		t.Errorf("err = %v", err)
	}
}

func TestATokenIsNotShownWhenItCannotBeAHeader(t *testing.T) {
	e, err := New("http://127.0.0.1:1", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Export(t.Context(), token+"\n", nil); err == nil || strings.Contains(err.Error(), token) {
		t.Errorf("err = %v", err)
	}
}

func TestARefusalCountsWithoutItsBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer server.Close()
	if status, err := export(t, server.URL); status != http.StatusUnauthorized || err != nil {
		t.Errorf("%d, %v", status, err)
	}
}

func TestACancelledRequestSaysSo(t *testing.T) {
	e, err := New("http://127.0.0.1:1", time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := e.Export(ctx, token, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestRejectedReadsBothFormsOfTheNumber(t *testing.T) {
	for body, want := range map[string]int64{
		`{"partialSuccess":{"rejectedLogRecords":"2"}}`: 2,
		`{"partialSuccess":{"rejectedLogRecords":2}}`:   2,
		`{"partialSuccess":{"errorMessage":"a hint"}}`:  0,
		`{}`: 0, ``: 0, " \n": 0,
	} {
		if got, err := rejected([]byte(body)); got != want || err != nil {
			t.Errorf("%s: %d, %v, want %d", body, got, err, want)
		}
	}
}

// Nobody knows then how many events were left out.
func TestASuccessThatCannotBeReadIsUnclear(t *testing.T) {
	long := `{"partialSuccess":{"rejectedLogRecords":"1","errorMessage":"` + strings.Repeat("x", 1<<20) + `"}}`
	for name, c := range map[string]struct {
		body    string
		unclear bool
	}{
		"nothing": {"", false}, "a full success": {"{}", false}, "a page": {"<html>", true}, "half": {long[:100], true}, "too long": {long, true},
		"too long, and good up to there": {`{}` + strings.Repeat(" ", 1<<20), true}, "no number": {`{"partialSuccess":{"rejectedLogRecords":1.5}}`, true},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, c.body) }))
		e, err := New(server.URL, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := e.Export(t.Context(), token, make([]usage.Event, 2)); err != nil || got.Status != 200 || got.Unclear != c.unclear {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
		server.Close()
	}
}

// afterHeaders calls do when the answer has begun.
type afterHeaders struct {
	http.RoundTripper
	do func()
}

func (a afterHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	defer a.do()
	return a.RoundTripper.RoundTrip(r)
}

// The rest of the answer could have said that events were left out.
func TestASuccessThatIsCutOffIsUnclear(t *testing.T) {
	goOn := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("short"))
		if r.URL.Path == "/slow/v1/logs" {
			_ = http.NewResponseController(w).Flush()
			<-goOn
		}
	}))
	defer server.Close()
	defer close(goOn)
	e, err := New(server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.Export(t.Context(), token, nil); err != nil || got.Status != 200 || !got.Unclear {
		t.Errorf("%+v, %v", got, err)
	}
	// Whoever ends the request themselves learns nothing about the address.
	if e, err = New(server.URL+"/slow", time.Now); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	e.client.Transport = afterHeaders{e.client.Transport, cancel}
	if got, err := e.Export(ctx, token, nil); !errors.Is(err, context.Canceled) || got.Unclear {
		t.Errorf("%+v, %v", got, err)
	}
}

// The question of the doctor says nothing about anybody, and goes to nobody else.
func TestAProbeHasNoTokenAndNoReport(t *testing.T) {
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a redirect was followed") }))
	defer elsewhere.Close()
	at := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if _, has := r.Header["Authorization"]; has || string(body) != `{"resourceLogs":[]}` || r.URL.Path != "/v1/logs" {
			t.Errorf("%s %v %s", r.URL, r.Header, body)
		}
		http.Redirect(w, r, elsewhere.URL, http.StatusTemporaryRedirect)
	}))
	defer at.Close()
	probe := func(address string) (int, error) {
		e, err := New(address, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		return e.Probe(t.Context())
	}
	if status, err := probe(at.URL); status != http.StatusTemporaryRedirect || err != nil {
		t.Errorf("%d, %v", status, err)
	}
	secure := httptest.NewTLSServer(http.NotFoundHandler())
	defer secure.Close()
	if _, err := probe(secure.URL); !errors.Is(err, ErrCertificate) {
		t.Errorf("a certificate that nobody knows: %v", err)
	}
	at.Close()
	if status, err := probe(at.URL); status != 0 || err == nil {
		t.Errorf("nobody is there: %d, %v", status, err)
	}
}
