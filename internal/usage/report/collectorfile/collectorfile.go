// Package collectorfile reads the usage reports of herdsman from the file that the
// file exporter of an OpenTelemetry Collector writes: OTLP logs in JSON, with one
// request or batch on each line.
package collectorfile

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"time"

	"github.com/arafathusayn/herdsman/internal/usage/report"
)

const (
	// maxLine is about a hundred times what herdsman sends in one request.
	maxLine = 8 << 20
	maxText = 320 // as long as an email address can be
	// Numbers above these are not real, and would only spoil a sum or a table.
	maxTokens  = 1 << 50
	maxPercent = 1e6

	eventActive = "herdsman.usage.active"
	eventLimit  = "herdsman.usage.limit"
	eventTokens = "herdsman.usage.tokens"
	// These are added by the Collector, from the token that it checked.
	verifiedEmail   = "verified.email"
	verifiedSubject = "verified.subject"
)

// Log is a report.Events.
type Log struct {
	from    io.Reader
	maxLine int
}

// New returns the reports in a file of the Collector.
func New(from io.Reader) *Log { return &Log{from: from, maxLine: maxLine} }

// Each implements report.Events.
func (l *Log) Each(take func(report.Event)) (report.Skipped, error) {
	var skipped report.Skipped
	in := bufio.NewReaderSize(l.from, 64<<10)
	var line []byte
	for {
		var whole bool
		var err error
		line, whole, err = next(in, line[:0], l.maxLine)
		if err != nil && !errors.Is(err, io.EOF) {
			return skipped, err
		}
		if !whole {
			skipped.Lines++
		} else if text := bytes.TrimSpace(line); len(text) > 0 {
			read(text, take, &skipped)
		}
		if err != nil {
			return skipped, nil
		}
	}
}

// next reads one line into buffer. Of a line that is too long it keeps nothing, and
// says that it is not whole.
func next(in *bufio.Reader, buffer []byte, limit int) (line []byte, whole bool, err error) {
	whole = true
	for {
		part, err := in.ReadSlice('\n')
		if whole = whole && len(buffer)+len(part) <= limit; whole {
			buffer = append(buffer, part...)
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return buffer, whole, err
		}
	}
}

// request is the part of an OTLP logs request that is read. Each record is read by
// itself, so that a bad one spoils no other.
type request struct {
	ResourceLogs []struct {
		ScopeLogs []struct {
			LogRecords []json.RawMessage `json:"logRecords"`
		} `json:"scopeLogs"`
	} `json:"resourceLogs"`
}

type record struct {
	Time       json.Number `json:"timeUnixNano"`
	EventName  string      `json:"eventName"`
	Attributes []struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	} `json:"attributes"`
}

func read(line []byte, take func(report.Event), skipped *report.Skipped) {
	var r request
	if json.Unmarshal(line, &r) != nil {
		skipped.Lines++
		return
	}
	if r.ResourceLogs == nil { // Metrics or traces, in a file for everything.
		skipped.Others++
	}
	for _, resource := range r.ResourceLogs {
		for _, scope := range resource.ScopeLogs {
			for _, raw := range scope.LogRecords {
				event, ours, ok := parse(raw)
				switch {
				case !ours:
					skipped.Others++
				case !ok:
					skipped.Reports++
				default:
					take(event)
				}
			}
		}
	}
}

// parse reads one record. ours says whether it is from herdsman, and ok whether all
// that the report needs of it can be read.
func parse(raw json.RawMessage) (event report.Event, ours, ok bool) {
	var r record
	err := json.Unmarshal(raw, &r)
	if r.EventName != eventActive && r.EventName != eventLimit && r.EventName != eventTokens {
		return report.Event{}, false, false
	}
	nanos, badTime := r.Time.Int64()
	if err != nil || badTime != nil || nanos <= 0 {
		return report.Event{}, true, false
	}
	facts := attributes{values: map[string]json.RawMessage{}}
	for _, a := range r.Attributes {
		if _, twice := facts.values[a.Key]; twice {
			a.Value = nil // Nobody can say which one counts, so it cannot be read.
		}
		facts.values[a.Key] = a.Value
	}
	event = report.Event{Time: time.Unix(0, nanos).UTC(), ID: facts.required("event.id")}
	switch r.EventName {
	case eventActive:
		event.Fact = report.Active{}
	case eventLimit:
		event.Fact = facts.limit(event.Time)
	case eventTokens:
		event.Fact = facts.tokens()
	}
	if facts.bad {
		return report.Event{}, true, false
	}
	// A sender without one good email is nobody, and no broken report.
	event.Email, event.Subject = facts.text(verifiedEmail), facts.text(verifiedSubject)
	return event, true, true
}

// attributes reads the values of a record by their names. bad is set when one is of
// another type or cannot be right.
type attributes struct {
	values map[string]json.RawMessage
	bad    bool
}

func (a *attributes) limit(observed time.Time) report.Limit {
	l := report.Limit{
		Service: a.required("service"),
		Company: a.required("account.kind") == "company",
		Name:    a.text("limit.name"),
		Applies: a.text("limit.state") != "not_applicable",
	}
	if n, ok := a.whole("limit.window_seconds"); ok {
		a.check(n <= math.MaxInt64/int64(time.Second))
		l.Window = time.Duration(n) * time.Second
	}
	if used, ok := a.number("limit.used_percent"); ok {
		a.check(used >= 0 && used <= maxPercent)
		used = math.Abs(used) // -0 is 0
		l.Used = &used
	}
	if text := a.text("limit.resets_at"); text != "" {
		at, err := time.Parse(time.RFC3339Nano, text)
		l.ResetsAt = at.UTC()
		// In UTC it can be in the year 10000, which nothing can write.
		a.check(err == nil && at.After(observed) && l.ResetsAt.Year() <= 9999)
	}
	return l
}

func (a *attributes) tokens() report.Tokens {
	t := report.Tokens{Service: a.required("service"), Personal: a.required("account.kind") == "personal", Counts: map[report.Kind]int64{}}
	for _, kind := range report.Kinds {
		if n, ok := a.whole("tokens." + string(kind)); ok {
			a.check(n <= maxTokens)
			t.Counts[kind] = n
		}
	}
	if raw, ok := a.values["tokens.complete"]; ok {
		var v struct {
			Bool *bool `json:"boolValue"`
		}
		if a.check(json.Unmarshal(raw, &v) == nil && v.Bool != nil) {
			t.Complete = *v.Bool
		}
	}
	return t
}

func (a *attributes) check(good bool) bool {
	a.bad = a.bad || !good
	return good
}

func (a *attributes) required(key string) string {
	text := a.text(key)
	a.check(text != "")
	return text
}

func (a *attributes) text(key string) string {
	raw, ok := a.values[key]
	if !ok {
		return ""
	}
	var v struct {
		Text *string `json:"stringValue"`
	}
	if !a.check(json.Unmarshal(raw, &v) == nil && v.Text != nil && len(*v.Text) <= maxText) {
		return ""
	}
	return *v.Text
}

// whole reads a count, which proto3 writes as text.
func (a *attributes) whole(key string) (int64, bool) {
	raw, ok := a.values[key]
	if !ok {
		return 0, false
	}
	var v struct {
		Int json.Number `json:"intValue"`
	}
	err := json.Unmarshal(raw, &v)
	n, bad := v.Int.Int64()
	return n, a.check(err == nil && bad == nil && n >= 0)
}

func (a *attributes) number(key string) (float64, bool) {
	raw, ok := a.values[key]
	if !ok {
		return 0, false
	}
	var v struct {
		Double *float64    `json:"doubleValue"`
		Int    json.Number `json:"intValue"`
	}
	err := json.Unmarshal(raw, &v)
	if v.Double != nil {
		return *v.Double, a.check(err == nil)
	}
	n, bad := v.Int.Float64()
	return n, a.check(err == nil && bad == nil)
}
