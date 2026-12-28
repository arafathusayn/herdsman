package trace

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/otlp"
)

const (
	otlpPath  = "/v1/traces"
	otlpBatch = 512

	statusOK     = 1
	statusError  = 2
	spanInternal = 1
)

type otlpStatus struct {
	Code int `json:"code,omitempty"`
}

type otlpSpan struct {
	TraceID      string           `json:"traceId"`
	SpanID       string           `json:"spanId"`
	ParentSpanID string           `json:"parentSpanId,omitempty"`
	Name         string           `json:"name"`
	Kind         int              `json:"kind"`
	Start        string           `json:"startTimeUnixNano"`
	End          string           `json:"endTimeUnixNano"`
	Attributes   []otlp.Attribute `json:"attributes"`
	Status       otlpStatus       `json:"status"`
}

type otlpScopeSpans struct {
	Scope otlp.Scope `json:"scope"`
	Spans []otlpSpan `json:"spans"`
}

type otlpResourceSpans struct {
	Resource   otlp.Resource    `json:"resource"`
	ScopeSpans []otlpScopeSpans `json:"scopeSpans"`
}

type otlpRequest struct {
	ResourceSpans []otlpResourceSpans `json:"resourceSpans"`
}

// otlpReply is a collector's answer. Rejected spans arrive with a success
// status. proto3 JSON writes the count as a string, others as a number;
// json.Number takes both.
type otlpReply struct {
	PartialSuccess struct {
		RejectedSpans json.Number `json:"rejectedSpans"`
		ErrorMessage  string      `json:"errorMessage"`
	} `json:"partialSuccess"`
}

func toOTLP(span Span) otlpSpan {
	attributes := []otlp.Attribute{otlp.Text("herdsman.kind", span.Kind)}
	if span.Task != "" {
		attributes = append(attributes, otlp.Text("herdsman.task", span.Task))
	}
	if span.Args != "" {
		attributes = append(attributes, otlp.Text("herdsman.args", span.Args))
	}
	if span.Tokens != nil {
		attributes = append(attributes, otlp.Int("herdsman.tokens", *span.Tokens))
	}
	if span.CostMicros != nil {
		attributes = append(attributes, otlp.Int("herdsman.cost_micros", *span.CostMicros))
	}
	if span.StartApproximate {
		attributes = append(attributes, otlp.Bool("herdsman.start_approximate", span.StartApproximate))
	}
	var status otlpStatus
	if span.Exit != nil {
		attributes = append(attributes, otlp.Int("herdsman.exit", int64(*span.Exit)))
		status.Code = statusOK
		if *span.Exit != 0 {
			status.Code = statusError
		}
	}
	return otlpSpan{
		TraceID: span.TraceID, SpanID: span.SpanID, ParentSpanID: span.ParentID, Name: span.Name, Kind: spanInternal,
		Start:      strconv.FormatInt(span.Start.UnixNano(), 10),
		End:        strconv.FormatInt(span.end().UnixNano(), 10),
		Attributes: attributes, Status: status,
	}
}

// otlpURL makes the address to post to. Spans name commands and tasks, so plain
// HTTP is for this machine only.
func otlpURL(endpoint string) (string, error) {
	target, err := otlp.URL(endpoint, otlpPath)
	if err != nil {
		return "", fmt.Errorf("trace: %w", err)
	}
	return target, nil
}

// ExportOTLP posts the trace as OTLP over HTTP with JSON bodies, in batches. A
// redirect is an error, so that spans go only to the address that was given.
func ExportOTLP(ctx context.Context, endpoint string, trace Trace) error {
	target, err := otlpURL(endpoint)
	if err != nil {
		return err
	}
	client := otlp.NewClient(nil)
	resource := otlp.Resource{Attributes: []otlp.Attribute{otlp.Text("service.name", "herdsman"), otlp.Text("herdsman.route", trace.Route)}}
	for start := 0; start < len(trace.Spans); start += otlpBatch {
		batch := make([]otlpSpan, 0, otlpBatch)
		for _, span := range trace.Spans[start:min(start+otlpBatch, len(trace.Spans))] {
			batch = append(batch, toOTLP(span))
		}
		request := otlpRequest{ResourceSpans: []otlpResourceSpans{{
			Resource:   resource,
			ScopeSpans: []otlpScopeSpans{{Scope: otlp.Scope{Name: "herdsman", Version: SchemaVersion}, Spans: batch}},
		}}}
		if err := postOTLP(ctx, client, target, request); err != nil {
			return fmt.Errorf("trace: otlp: after %d of %d spans: %w", start, len(trace.Spans), err)
		}
	}
	return nil
}

func postOTLP(ctx context.Context, client *http.Client, target string, payload otlpRequest) error {
	// The payload holds only strings, integers and booleans, which always encode.
	body, _ := json.Marshal(payload)
	reply, err := otlp.Post(ctx, client, target, nil, body)
	if err != nil {
		return err
	}
	if !reply.OK() {
		return fmt.Errorf("collector answered %d", reply.Status)
	}
	var parsed otlpReply
	if json.Unmarshal(reply.Body, &parsed) != nil {
		return nil // A success need not carry a body, or a JSON one.
	}
	if rejected := parsed.PartialSuccess.RejectedSpans.String(); rejected != "" && rejected != "0" {
		return fmt.Errorf("collector rejected %s spans: %s", rejected, parsed.PartialSuccess.ErrorMessage)
	}
	return nil
}
