// Package otlplogs reads the usage reports that a computer sends as OTLP logs over HTTP
// with JSON bodies, and says what to answer. It knows neither the person, who comes from
// the credential, nor any address.
//
// The answers are made for the sender of herdsman 1.0.0-rc.1, which cannot be changed
// any more. It drops a report for good after 400, 413, 422, 500 and every other status
// that it does not know, and keeps it after 503. So whatever can pass is a 503.
// docs/adr/0050 has the table.
package otlplogs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

const (
	// MaxBody is the most bytes of a request. The sender puts at most 100 reports into
	// one, so each can have more than 80,000 bytes. Its longest report has less than
	// 1,500 besides the names of the limit and the plan. It takes those from the AI tool
	// as they are, and nothing but this bounds them here.
	MaxBody = 8 << 20
	// maxRecords is ten times what the sender puts into one request.
	maxRecords = 1000
	// maxParts bounds the resources, the scopes in each and the attributes of a record.
	maxParts = 100
	// retryAfter is short, because the sender itself waits longer after each failure.
	retryAfter = 30 * time.Second
)

// Answer is what the sender gets.
type Answer struct {
	Status     int
	RetryAfter time.Duration // 0 for none
	Body       []byte
	// Err is why, for the Cloud's own log, and nil when all is well. From Take it never
	// has anything that came with the request.
	Err error
}

// Write sends the answer.
func (a Answer) Write(w http.ResponseWriter) {
	if a.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64(math.Ceil(a.RetryAfter.Seconds())), 10))
	}
	if a.Body != nil {
		w.Header().Set("Content-Type", "application/json")
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// Later is the answer to every trouble that can pass. The sender keeps its reports. why
// goes to the log as it is.
func Later(why error) Answer {
	return Answer{Status: http.StatusServiceUnavailable, RetryAfter: retryAfter, Err: why}
}

var (
	// ErrTooLarge is a request over one of the limits.
	ErrTooLarge = errors.New("otlp logs: the request is too large")
	// ErrFormat is a body that is no OTLP logs request.
	ErrFormat = errors.New("otlp logs: the body is not a logs request in JSON")
	// ErrStore is a store that did not keep the reports. Its own words can have parts of
	// them, so they are not repeated: whoever makes the store tells what is wrong with it.
	ErrStore = errors.New("otlp logs: the reports could not be stored")
)

// Keep stores the reports of the person of the request, all or none, and counts those
// that can never be right.
type Keep func(ctx context.Context, reports []usage.Report) (refused int, err error)

// Take reads one request, gives its reports to keep and returns the answer. It does not
// panic, and nothing that can pass is answered in a way that makes the sender drop a
// report.
func Take(ctx context.Context, body io.Reader, keep Keep) (answer Answer) {
	defer func() {
		if p := recover(); p != nil {
			// The text of a panic can have parts of the request, so only its type is told.
			answer = Later(fmt.Errorf("otlp logs: a panic of type %T", p))
		}
	}()
	raw, err := io.ReadAll(io.LimitReader(body, MaxBody+1))
	if _, large := errors.AsType[*http.MaxBytesError](err); large {
		return Answer{Status: http.StatusRequestEntityTooLarge, Err: ErrTooLarge}
	}
	if err != nil {
		return Later(errors.New("otlp logs: the body did not arrive whole"))
	}
	reports, refused, err := Decode(raw)
	switch {
	case errors.Is(err, ErrTooLarge): // The sender halves the request until it fits.
		return Answer{Status: http.StatusRequestEntityTooLarge, Err: err}
	case err != nil:
		return Answer{Status: http.StatusBadRequest, Err: err}
	}
	if len(reports) > 0 {
		more, err := keep(ctx, reports)
		if err != nil {
			return Later(ErrStore)
		}
		refused += more
	}
	if refused == 0 {
		return Answer{Status: http.StatusOK, Body: []byte(`{"partialSuccess":{}}`)}
	}
	// The good ones are kept by now. The sender does not learn which ones are bad: it
	// halves the request until it knows, and what comes again counts once.
	return Answer{
		Status: http.StatusOK,
		Body:   fmt.Appendf(nil, `{"partialSuccess":{"rejectedLogRecords":"%d","errorMessage":"some reports cannot be read"}}`, refused),
		Err:    fmt.Errorf("otlp logs: %d reports cannot be read", refused),
	}
}

// array reads a JSON array of at most so many items. It stops at the first one more, so
// that a small body cannot ask for much memory.
func array[T any](raw []byte, most int) ([]T, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	in := json.NewDecoder(bytes.NewReader(raw))
	if open, err := in.Token(); err != nil || open != json.Delim('[') {
		return nil, ErrFormat
	}
	var out []T
	for in.More() {
		if len(out) == most {
			return nil, ErrTooLarge
		}
		var item T
		if in.Decode(&item) != nil {
			return nil, ErrFormat // The error itself can have parts of the request.
		}
		out = append(out, item)
	}
	return out, nil
}

// request, resource and scope are the parts of an OTLP logs request that are read. The
// arrays in them stay as they came until it is known how many items may be read.
type request struct {
	ResourceLogs json.RawMessage `json:"resourceLogs"`
}

type resource struct {
	ScopeLogs json.RawMessage `json:"scopeLogs"`
}

type scope struct {
	LogRecords json.RawMessage `json:"logRecords"`
}

// record is read by itself, so that a bad one spoils no other.
type record struct {
	Time       json.Number     `json:"timeUnixNano"`
	EventName  string          `json:"eventName"`
	Attributes json.RawMessage `json:"attributes"`
}

type attribute struct {
	Key   string `json:"key"`
	Value value  `json:"value"`
}

// value has at most one of its fields set, or it cannot be read. OTLP allows a whole
// number as a text and as a number, and json.Number takes both as they are written. No
// report has a value of the last three types.
type value struct {
	String *string     `json:"stringValue"`
	Int    json.Number `json:"intValue"`
	Double *float64    `json:"doubleValue"`
	Bool   *bool       `json:"boolValue"`
	Bytes  any         `json:"bytesValue"`
	Array  any         `json:"arrayValue"`
	List   any         `json:"kvlistValue"`
}

// UnmarshalJSON implements json.Unmarshaler. When an attribute has two values, the last
// one counts. Without this, JSON would give a mixture of them.
func (v *value) UnmarshalJSON(raw []byte) error {
	type plain value
	var p plain
	err := json.Unmarshal(raw, &p)
	*v = value(p)
	set := 0
	for _, is := range []bool{p.String != nil, p.Int != "", p.Double != nil, p.Bool != nil, p.Bytes != nil, p.Array != nil, p.List != nil} {
		if is {
			set++
		}
	}
	if set > 1 {
		return ErrFormat
	}
	return err
}

// Decode reads a request. It counts the records that cannot be read. Whether the facts
// of the others can be right is not its business.
func Decode(raw []byte) (reports []usage.Report, unreadable int, err error) {
	if len(raw) > MaxBody {
		return nil, 0, ErrTooLarge
	}
	var r request
	if !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) || json.Unmarshal(raw, &r) != nil {
		return nil, 0, ErrFormat
	}
	resources, err := array[resource](r.ResourceLogs, maxParts)
	if err != nil {
		return nil, 0, err
	}
	left := maxRecords // for all scopes together
	for _, r := range resources {
		scopes, err := array[scope](r.ScopeLogs, maxParts)
		if err != nil {
			return nil, 0, err
		}
		for _, s := range scopes {
			records, err := array[json.RawMessage](s.LogRecords, left)
			if err != nil {
				return nil, 0, err
			}
			left -= len(records)
			for _, raw := range records {
				if report, ok := read(raw); ok {
					reports = append(reports, report)
				} else {
					unreadable++
				}
			}
		}
	}
	return reports, unreadable, nil
}

func read(raw json.RawMessage) (usage.Report, bool) {
	var r record
	if json.Unmarshal(raw, &r) != nil {
		return usage.Report{}, false
	}
	nanos, err := r.Time.Int64()
	if err != nil {
		return usage.Report{}, false
	}
	list, err := array[attribute](r.Attributes, maxParts)
	if err != nil {
		return usage.Report{}, false
	}
	a := attributes{values: map[string]value{}}
	for _, each := range list {
		if _, twice := a.values[each.Key]; twice {
			return usage.Report{}, false // Nobody can say which one counts.
		}
		a.values[each.Key] = each.Value
	}
	report := usage.Report{ID: a.text("event.id"), Time: time.Unix(0, nanos).UTC()}
	switch r.EventName {
	case "herdsman.usage.active":
		report.Fact = usage.Active{}
	case "herdsman.usage.limit":
		report.Fact = a.limit()
	case "herdsman.usage.tokens":
		report.Fact = a.tokens()
	default:
		return usage.Report{}, false
	}
	return report, !a.bad
}

// attributes reads the values of a record by their names. Those that nobody asks for,
// such as the plan, are left out. bad is set when one is of another type.
type attributes struct {
	values map[string]value
	bad    bool
}

func (a *attributes) limit() usage.Limit {
	l := usage.Limit{
		Service: a.text("service"), Account: usage.Account(a.text("account.kind")),
		Name: a.text("limit.name"), Applies: a.text("limit.state") != "not_applicable",
	}
	if n, ok := a.whole("limit.window_seconds"); ok {
		a.check(n >= 0 && n <= math.MaxInt64/int64(time.Second))
		l.Window = time.Duration(n) * time.Second
	}
	if v, ok := a.values["limit.used_percent"]; ok {
		used := 0.0
		switch {
		case v.Double != nil:
			used = *v.Double
		case v.Int != "":
			n, _ := a.whole("limit.used_percent")
			used = float64(n)
		default:
			a.check(false)
		}
		if used == 0 {
			used = math.Abs(used) // -0 is 0
		}
		l.Used = &used
	}
	if text := a.text("limit.resets_at"); text != "" {
		at, err := time.Parse(time.RFC3339Nano, text)
		a.check(err == nil)
		l.ResetsAt = at.UTC()
	}
	return l
}

func (a *attributes) tokens() usage.Tokens {
	t := usage.Tokens{Service: a.text("service"), Account: usage.Account(a.text("account.kind")), Tally: usage.Tally{Counts: usage.Counts{}}}
	for _, kind := range usage.Kinds() {
		if n, ok := a.whole("tokens." + string(kind)); ok {
			t.Counts[kind] = n
		}
	}
	if v, ok := a.values["tokens.complete"]; ok && a.check(v.Bool != nil) {
		t.Complete = *v.Bool
	}
	return t
}

func (a *attributes) check(good bool) bool {
	a.bad = a.bad || !good
	return good
}

func (a *attributes) text(key string) string {
	v, ok := a.values[key]
	if !ok || !a.check(v.String != nil) {
		return ""
	}
	return *v.String
}

// whole reads a whole number, and never by way of one that has a fraction.
func (a *attributes) whole(key string) (int64, bool) {
	v, ok := a.values[key]
	if !ok || !a.check(v.Int != "") {
		return 0, false
	}
	n, err := v.Int.Int64()
	return n, a.check(err == nil)
}
