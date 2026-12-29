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
	"unicode/utf8"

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
// report. size is the length that the request names, or less than 0 without one.
func Take(ctx context.Context, body io.Reader, size int64, keep Keep) (answer Answer) {
	defer func() {
		if p := recover(); p != nil {
			// The text of a panic can have parts of the request, so only its type is told.
			answer = Later(fmt.Errorf("otlp logs: a panic of type %T", p))
		}
	}()
	raw, err := whole(body, size)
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

// whole reads a body into memory of its size. To grow it on the way would take more than
// twice as much.
func whole(body io.Reader, size int64) ([]byte, error) {
	if size < 0 || size > MaxBody {
		size = MaxBody
	}
	raw := bytes.NewBuffer(make([]byte, 0, size+bytes.MinRead)) // so much is free at each read
	_, err := raw.ReadFrom(io.LimitReader(body, MaxBody+1))
	return raw.Bytes(), err
}

// value has at most one of its fields set, or it cannot be read. OTLP allows a whole
// number as a text and as a number, and json.Number takes both as they are written. No
// report has a value of the last three types, so of those only this is known.
type value struct {
	String *string     `json:"stringValue"`
	Int    json.Number `json:"intValue"`
	Double *float64    `json:"doubleValue"`
	Bool   *bool       `json:"boolValue"`
	Bytes  present     `json:"bytesValue"`
	Array  present     `json:"arrayValue"`
	List   present     `json:"kvlistValue"`
}

// present says that there is a value, and keeps nothing of it.
type present bool

// UnmarshalJSON implements json.Unmarshaler.
func (p *present) UnmarshalJSON(raw []byte) error { *p = present(!isNull(raw)); return nil }

func (v value) one() bool {
	set := 0
	for _, is := range []bool{v.String != nil, v.Int != "", v.Double != nil, v.Bool != nil, bool(v.Bytes), bool(v.Array), bool(v.List)} {
		if is {
			set++
		}
	}
	return set <= 1
}

// Decode reads a request. It counts the records that cannot be read. Whether the facts
// of the others can be right is not its business. The reports have nothing of raw.
func Decode(raw []byte) (reports []usage.Report, unreadable int, err error) {
	if len(raw) > MaxBody {
		return nil, 0, ErrTooLarge
	}
	// JSON is UTF-8, and a reader of it would make three bytes of each one that is not.
	if raw = space(raw); !utf8.Valid(raw) || !json.Valid(raw) || raw[0] != '{' {
		return nil, 0, ErrFormat
	}
	err = parts(raw, "resourceLogs", maxParts, func(resource []byte) error {
		return parts(resource, "scopeLogs", maxParts, func(scope []byte) error {
			// The limit is for all scopes together.
			return parts(scope, "logRecords", maxRecords-len(reports)-unreadable, func(record []byte) error {
				if report, ok := read(record); ok {
					reports = append(reports, report)
				} else {
					unreadable++
				}
				return nil
			})
		})
	})
	if err != nil {
		return nil, 0, err
	}
	return reports, unreadable, nil
}

// parts gives the items of an array in an object, at most so many. It stops at the first
// one more, so that a small body cannot ask for much work.
func parts(object []byte, key string, most int, take func([]byte) error) error {
	list, err := member(object, key)
	if err != nil {
		return err
	}
	n := 0
	return items(list, func(one []byte) error {
		if n++; n > most {
			return ErrTooLarge
		}
		return take(one)
	})
}

// field reads a value of an object, and says whether it is there and of the right type.
func field[T any](object []byte, key string) (out T, ok bool) {
	raw, err := member(object, key)
	return out, err == nil && !isNull(raw) && json.Unmarshal(raw, &out) == nil
}

// read reads a record by itself, so that a bad one spoils no other.
func read(record []byte) (usage.Report, bool) {
	at, ok := field[json.Number](record, "timeUnixNano")
	nanos, err := at.Int64()
	if !ok || err != nil {
		return usage.Report{}, false
	}
	name, ok := field[string](record, "eventName")
	if !ok {
		return usage.Report{}, false
	}
	a := attributes{values: map[string][]byte{}}
	if parts(record, "attributes", maxParts, func(one []byte) error {
		key, ok := field[string](one, "key")
		if _, twice := a.values[key]; !ok || twice {
			return ErrFormat // Nobody can say which one counts.
		}
		raw, err := member(one, "value")
		a.values[key] = raw
		return err
	}) != nil {
		return usage.Report{}, false
	}
	report := usage.Report{ID: a.text("event.id"), Time: time.Unix(0, nanos).UTC()}
	switch name {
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
	values map[string][]byte // as they came
	bad    bool
}

// value reads the value of a name, and says whether it is there.
func (a *attributes) value(key string) (v value, there bool) {
	raw, there := a.values[key]
	if !there || isNull(raw) {
		return v, there
	}
	return v, a.check(json.Unmarshal(raw, &v) == nil && v.one())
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
	if v, ok := a.value("limit.used_percent"); ok {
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
	if v, ok := a.value("tokens.complete"); ok && a.check(v.Bool != nil) {
		t.Complete = *v.Bool
	}
	return t
}

func (a *attributes) check(good bool) bool {
	a.bad = a.bad || !good
	return good
}

func (a *attributes) text(key string) string {
	v, ok := a.value(key)
	if !ok || !a.check(v.String != nil) {
		return ""
	}
	return *v.String
}

// whole reads a whole number, and never by way of one that has a fraction.
func (a *attributes) whole(key string) (int64, bool) {
	v, ok := a.value(key)
	if !ok || !a.check(v.Int != "") {
		return 0, false
	}
	n, err := v.Int.Int64()
	return n, a.check(err == nil)
}
