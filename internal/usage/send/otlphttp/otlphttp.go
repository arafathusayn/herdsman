// Package otlphttp sends usage events to an OpenTelemetry Collector, as log records
// over HTTP.
package otlphttp

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"syscall"
	"time"

	"github.com/arafathusayn/herdsman/internal/otlp"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/send"
)

const (
	logsPath = "/v1/logs"
	eventID  = "event.id"
	// unused is how long a connection stays open for the next request, so that none
	// is left soon after the reports end.
	unused = 5 * time.Second
)

// logRecord has no body: the facts are its attributes.
type logRecord struct {
	Time       string           `json:"timeUnixNano"`
	EventName  string           `json:"eventName"`
	Attributes []otlp.Attribute `json:"attributes"`
}

type scopeLogs struct {
	Scope      otlp.Scope  `json:"scope"`
	LogRecords []logRecord `json:"logRecords"`
}

type resourceLogs struct {
	Resource  otlp.Resource `json:"resource"`
	ScopeLogs []scopeLogs   `json:"scopeLogs"`
}

type request struct {
	ResourceLogs []resourceLogs `json:"resourceLogs"`
}

// reply is what a success can carry. proto3 JSON writes the count as a string,
// others as a number; json.Number takes both.
type reply struct {
	PartialSuccess struct {
		RejectedLogRecords json.Number `json:"rejectedLogRecords"`
	} `json:"partialSuccess"`
}

// Exporter is a send.Exporter for one address.
type Exporter struct {
	target string
	client *http.Client
	now    func() time.Time
}

// New returns the exporter for an address: the base address of a collector, or its
// full path for logs. It has to be https, or on this machine.
func New(endpoint string, now func() time.Time) (*Exporter, error) {
	target, err := otlp.URL(endpoint, logsPath)
	if err != nil {
		return nil, err
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.IdleConnTimeout = unused
	return &Exporter{target: target, client: otlp.NewClient(transport), now: now}, nil
}

// Export implements send.Exporter. The token goes to the address of New alone,
// because no redirect is followed.
func (e *Exporter) Export(ctx context.Context, token string, events []usage.Event) (send.Answer, error) {
	records := make([]logRecord, len(events))
	for i, event := range events {
		records[i] = record(event)
	}
	body, err := json.Marshal(request{ResourceLogs: []resourceLogs{{
		Resource:  otlp.Resource{Attributes: []otlp.Attribute{otlp.Text("service.name", "herdsman")}},
		ScopeLogs: []scopeLogs{{Scope: otlp.Scope{Name: "herdsman"}, LogRecords: records}},
	}}})
	if err != nil {
		return send.Answer{}, errors.New("the reports cannot be written as JSON")
	}
	got, err := otlp.Post(ctx, e.client, e.target, http.Header{"Authorization": {"Bearer " + token}}, body)
	switch {
	case err != nil && got.Status == 0:
		return send.Answer{}, noAnswer(err)
	case err != nil && got.OK() && ctx.Err() != nil:
		return send.Answer{}, noAnswer(ctx.Err()) // It is not the address that cut it off.
	}
	answer := send.Answer{Status: got.Status, RetryAfter: e.retryAfter(got.Header.Get("Retry-After"))}
	if got.OK() { // A refusal counts without the rest of it. A success can have left events out.
		n, unread := rejected(got.Body)
		answer.Rejected, answer.Unclear = n, err != nil || unread != nil || got.Cut
	}
	return answer, nil
}

// Probe says how the address answers a request without a report. It carries no token
// and nothing about anybody.
func (e *Exporter) Probe(ctx context.Context) (status int, err error) {
	got, err := otlp.Post(ctx, e.client, e.target, nil, []byte(`{"resourceLogs":[]}`))
	if got.Status == 0 {
		return 0, noAnswer(err)
	}
	return got.Status, nil
}

// ErrCertificate is the error for an address that is not who it says.
var ErrCertificate = errors.New("the address cannot be trusted: its certificate is not good")

// noAnswer says what went wrong without the error itself, which can name the host.
func noAnswer(err error) error {
	var timeout net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("the address cannot be reached: it refuses the connection")
	case errors.As(err, &timeout) && timeout.Timeout():
		return errors.New("the address did not answer in time")
	}
	if _, ok := errors.AsType[*net.DNSError](err); ok {
		return errors.New("the address cannot be reached: its name is not known")
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return ErrCertificate
	}
	return errors.New("the connection to the address failed")
}

// rejected is how many records a success left out. It need not carry a body.
func rejected(body []byte) (int64, error) {
	var r reply
	if len(bytes.TrimSpace(body)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(body, &r); err != nil || r.PartialSuccess.RejectedLogRecords == "" {
		return 0, err
	}
	return r.PartialSuccess.RejectedLogRecords.Int64()
}

// retryAfter reads seconds or a date, and returns 0 for anything else. A number that
// is too large gives the largest.
func (e *Exporter) retryAfter(text string) time.Duration {
	if seconds, err := strconv.ParseUint(text, 10, 31); err == nil || errors.Is(err, strconv.ErrRange) {
		return time.Duration(seconds) * time.Second
	}
	if at, err := http.ParseTime(text); err == nil {
		return max(0, at.Sub(e.now()))
	}
	return 0
}

func record(event usage.Event) logRecord {
	attributes := []otlp.Attribute{otlp.Text(eventID, event.ID)}
	for _, key := range slices.Sorted(maps.Keys(event.Attributes)) {
		if key != eventID {
			attributes = append(attributes, attribute(key, event.Attributes[key]))
		}
	}
	return logRecord{Time: strconv.FormatInt(event.Time.UnixNano(), 10), EventName: event.Name, Attributes: attributes}
}

func attribute(key string, value any) otlp.Attribute {
	switch v := value.(type) {
	case string:
		return otlp.Text(key, v)
	case bool:
		return otlp.Bool(key, v)
	case int:
		return otlp.Int(key, int64(v))
	case int64:
		return otlp.Int(key, v)
	case float64:
		return otlp.Double(key, v)
	}
	return otlp.Text(key, fmt.Sprint(value))
}
