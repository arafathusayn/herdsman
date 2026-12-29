package otlplogs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/otlplogs"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/memory"
	"github.com/arafathusayn/herdsman/internal/cloud/usage/usagetest"
	local "github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/report"
	"github.com/arafathusayn/herdsman/internal/usage/report/collectorfile"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
)

var (
	ctx  = context.Background()
	week = usage.Period{From: time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC), To: time.Date(2027, 1, 4, 0, 0, 0, 0, time.UTC)}
)

// recorded has the bodies that the released 1.0.0-rc.1 sent to a test server, byte for
// byte: one for each kind of report. All numbers and accounts in them were invented.
func recorded(t testing.TB, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

var kinds = []string{"active", "limits", "tokens"}

func keepFor(r *usage.Reports) otlplogs.Keep {
	return func(ctx context.Context, reports []usage.Report) (int, error) { return r.Keep(ctx, "ann", reports) }
}

func answer(t testing.TB, r *usage.Reports) string {
	t.Helper()
	got, err := usagetest.AskPeople(ctx, r, usage.Question{May: usage.Filter{Owner: "ann"}, In: week})
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// take is a request that does not name its length.
func take(ctx context.Context, body io.Reader, keep otlplogs.Keep) otlplogs.Answer {
	return otlplogs.Take(ctx, body, -1, keep)
}

func TestTheRecordingIsRead(t *testing.T) {
	r := usage.NewReports(&memory.Store{})
	for _, name := range kinds {
		if got := take(ctx, bytes.NewReader(recorded(t, name)), keepFor(r)); got.Status != 200 || string(got.Body) != `{"partialSuccess":{}}` || got.Err != nil {
			t.Errorf("%s: %d %s %v", name, got.Status, got.Body, got.Err)
		}
	}
	limit := func(name, window string, used, reset string) string {
		return fmt.Sprintf(`{"Service":"claude","Account":"company","Name":%q,"Window":%s,"Used":%s,"ResetsAt":%q,"Applies":true}`, name, window, used, reset)
	}
	// The recorded resets are 121 and 124 seconds after the first, which is one more
	// than two minutes, so there are two periods of each limit.
	want := `{"People":[{"Person":"ann","Days":1,"Tokens":[{"Service":"claude","Account":"personal","Counts":{"cache_read":9000,"cache_write":2100,"input":360,"output":135,"total":11595},"Complete":true}],"Limits":[` +
		strings.Join([]string{
			limit("five_hour", "18000000000000", "42.5", "2026-12-28T21:23:41Z"), limit("five_hour", "18000000000000", "52", "2026-12-28T21:25:45Z"),
			limit("seven_day", "604800000000000", "17", "2026-12-31T19:23:41Z"), limit("seven_day", "604800000000000", "17", "2026-12-31T19:25:45Z"),
		}, ",") + `],"SetAside":0}],"Tokens":null}`
	if got := answer(t, r); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// records takes the records out of a body, to send them in other requests.
func records(t testing.TB, body []byte) []json.RawMessage {
	t.Helper()
	var r struct {
		ResourceLogs []struct {
			ScopeLogs []struct {
				LogRecords []json.RawMessage `json:"logRecords"`
			} `json:"scopeLogs"`
		} `json:"resourceLogs"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		t.Fatal(err)
	}
	return r.ResourceLogs[0].ScopeLogs[0].LogRecords
}

func body(records ...json.RawMessage) []byte {
	parts := make([][]byte, len(records))
	for i, r := range records {
		parts[i] = r
	}
	return slices.Concat([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[`), bytes.Join(parts, []byte(",")), []byte(`]}]}]}`))
}

func TestTheRecordingTwiceAndInAnotherOrderGivesTheSame(t *testing.T) {
	var all []json.RawMessage
	first := usage.NewReports(&memory.Store{})
	for _, name := range kinds {
		take(ctx, bytes.NewReader(recorded(t, name)), keepFor(first))
		all = append(all, records(t, recorded(t, name))...)
	}
	want := answer(t, first)
	// The same session as it was before, with smaller numbers that were invented here.
	before := []byte(strings.NewReplacer(`"11595"`, `"5000"`, `"360"`, `"100"`, `"1798487101085866000"`, `"1798487000000000000"`).Replace(string(all[len(all)-1])))
	if bytes.Equal(before, all[len(all)-1]) {
		t.Fatal("the recording has other numbers than this test thinks")
	}
	all = append(all, before)
	rng := rand.New(rand.NewPCG(5, 6))
	for range 300 {
		again := usage.NewReports(&memory.Store{})
		twice := slices.Concat(all, all)
		rng.Shuffle(len(twice), func(i, j int) { twice[i], twice[j] = twice[j], twice[i] })
		for len(twice) > 0 {
			n := 1 + rng.IntN(len(twice))
			if got := take(ctx, bytes.NewReader(body(twice[:n]...)), keepFor(again)); got.Status != 200 || got.Err != nil {
				t.Fatalf("%d %v", got.Status, got.Err)
			}
			twice = twice[n:]
		}
		if got := answer(t, again); got != want {
			t.Fatalf("\n got %s\nwant %s", got, want)
		}
	}
}

func TestTheRecordingNamesNobody(t *testing.T) {
	digest := regexp.MustCompile(`^[0-9a-f]{64}$`)
	texts := regexp.MustCompile(`"stringValue":"([^"]*)"`)
	known := []string{"herdsman", "claude", "company", "personal", "reported", "five_hour", "seven_day"}
	for _, name := range kinds {
		for _, found := range texts.FindAllSubmatch(recorded(t, name), -1) {
			text := string(found[1])
			if _, err := time.Parse(time.RFC3339, text); err == nil || digest.MatchString(text) || slices.Contains(known, text) {
				continue
			}
			if _, err := time.Parse(time.DateOnly, text); err != nil {
				t.Errorf("%s has %q", name, text)
			}
		}
	}
}

// The sender takes the names of the plan and of a limit from the AI tool as they are.
// Everything else that it sends has a known length, so this is its largest request for
// a limit and a plan whose names have 13,000 bytes together.
func TestTheLargestRequestFits(t *testing.T) {
	number := int64(1) << 50
	var events []local.Event
	for i := range 100 {
		used := 1.2345678901234567e-300
		id := fmt.Sprintf("%064d", i)
		events = append(events, local.Event{ID: id, Name: local.EventLimit, Time: week.From, Attributes: map[string]any{
			"event.id": id, "service": "antigravity", "account.kind": "personal", "plan": strings.Repeat("<", 6500),
			"limit.name": strings.Repeat("<", 6500), "limit.state": "not_applicable", "limit.used_percent": used, "limit.window_seconds": int64(9223372036),
			"limit.resets_at": "2026-12-31T19:25:45.123456789+06:00", "day": "2026-12-28", "tokens.complete": false,
			"tokens.total": number, "tokens.input": number, "tokens.output": number, "tokens.cache_read": number, "tokens.cache_write": number,
		}})
	}
	kept := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > otlplogs.MaxBody || r.ContentLength < otlplogs.MaxBody*9/10 {
			t.Errorf("the request has %d bytes and the limit is %d", r.ContentLength, otlplogs.MaxBody)
		}
		take(r.Context(), r.Body, func(_ context.Context, reports []usage.Report) (int, error) {
			for _, each := range reports {
				if each.Check() == nil {
					kept++
				}
			}
			return 0, nil
		}).Write(w)
	}))
	defer server.Close()
	exporter, err := otlphttp.New(server.URL, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := exporter.Export(ctx, "token", events); err != nil || got.Status != 200 || kept != 100 {
		t.Errorf("%+v, %v, %d kept", got, err, kept)
	}
}

// queue is a send.Queue, clock a send.Clock that waits until the test goes on, and
// signIn a send.Tokens.
type queue struct {
	mu               sync.Mutex
	waiting, refused []string
	events           map[string]local.Event
}

func (q *queue) Next(limit int) (send.Batch, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	batch := send.Batch{Person: ann}
	for _, id := range q.waiting[:min(limit, len(q.waiting))] {
		batch.Items = append(batch.Items, send.Item{Event: q.events[id]})
	}
	return batch, nil
}

func (q *queue) Mark(items []send.Item, refused bool) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, item := range items {
		q.waiting = slices.DeleteFunc(q.waiting, func(id string) bool { return id == item.Event.ID })
		if refused {
			q.refused = append(q.refused, item.Event.ID)
		}
	}
	return nil
}

func (q *queue) Waiting() (int, error) { q.mu.Lock(); defer q.mu.Unlock(); return len(q.waiting), nil }

func (q *queue) look() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return fmt.Sprintf("waiting %v, refused %v", q.waiting, q.refused)
}

type wait struct {
	long time.Duration
	end  chan time.Time
}

type clock chan wait

func (clock) Now() time.Time { return time.Now() }
func (c clock) After(d time.Duration) <-chan time.Time {
	w := wait{d, make(chan time.Time, 1)}
	c <- w
	return w.end
}

func (c clock) next(t *testing.T) wait {
	t.Helper()
	select {
	case w := <-c:
		return w
	case <-time.After(30 * time.Second):
		t.Fatal("the sender does not come to rest")
		return wait{}
	}
}

var ann = local.Person{Issuer: "https://issuer.example", Subject: "ann"}

type signIn struct{}

func (signIn) Token(context.Context, string) (send.Token, error) {
	return send.Token{Value: "token", Person: ann}, nil
}

// The code that sends is still the one of 1.0.0-rc.1. It meets every row of the table
// in docs/adr/0050 here, first with the trouble and then without.
func TestWhatTheSenderDoesAfterEachAnswer(t *testing.T) {
	const (
		all    = "waiting [a b c d], refused []"
		none   = "waiting [], refused []"
		onlyB  = "waiting [], refused [b]"
		minute = time.Minute
	)
	fail := func(err error) otlplogs.Keep {
		return func(context.Context, []usage.Report) (int, error) { return 0, err }
	}
	for _, c := range []struct {
		name  string
		bad   string // the event that can never be right
		take  func(ctx context.Context, body io.Reader, keep otlplogs.Keep) otlplogs.Answer
		after string        // the queue when the sender rests
		rest  time.Duration // at least this long
		end   string        // the queue when the trouble has passed
	}{
		{name: "all is well", take: take, after: none, rest: minute, end: none},
		{name: "a report that can never be right", bad: "b", take: take, after: onlyB, rest: minute, end: onlyB},
		{name: "a store that is full or locked", take: func(ctx context.Context, body io.Reader, _ otlplogs.Keep) otlplogs.Answer {
			return take(ctx, body, fail(errors.New("database is locked")))
		}, after: all, rest: 30 * time.Second, end: none},
		{name: "a panic", take: func(ctx context.Context, body io.Reader, _ otlplogs.Keep) otlplogs.Answer {
			return take(ctx, body, func(context.Context, []usage.Report) (int, error) { panic("private") })
		}, after: all, rest: 30 * time.Second, end: none},
		{name: "a stop of the Cloud", take: func(ctx context.Context, body io.Reader, _ otlplogs.Keep) otlplogs.Answer {
			return take(ctx, body, fail(context.Canceled))
		}, after: all, rest: 30 * time.Second, end: none},
		{name: "a body that breaks off", take: func(ctx context.Context, body io.Reader, keep otlplogs.Keep) otlplogs.Answer {
			return take(ctx, io.MultiReader(io.LimitReader(body, 50), iotest.ErrReader(io.ErrUnexpectedEOF)), keep)
		}, after: all, rest: 30 * time.Second, end: none},
		{name: "no valid token", take: func(context.Context, io.Reader, otlplogs.Keep) otlplogs.Answer {
			return otlplogs.Answer{Status: 401}
		}, after: all, rest: time.Hour, end: none},
		{name: "a person without access", take: func(context.Context, io.Reader, otlplogs.Keep) otlplogs.Answer {
			return otlplogs.Answer{Status: 403}
		}, after: all, rest: time.Hour, end: none},
		{name: "a connection that is cut", take: func(context.Context, io.Reader, otlplogs.Keep) otlplogs.Answer {
			panic(http.ErrAbortHandler)
		}, after: all, rest: time.Second, end: none},
		{name: "a proxy without a Cloud behind it", take: func(context.Context, io.Reader, otlplogs.Keep) otlplogs.Answer {
			return otlplogs.Answer{Status: 502}
		}, after: all, rest: time.Second, end: none},
		// These two are why the Cloud never gives such an answer for a good report.
		{name: "500", take: func(context.Context, io.Reader, otlplogs.Keep) otlplogs.Answer {
			return otlplogs.Answer{Status: 500}
		}, after: "waiting [], refused [a b c d]", rest: minute, end: "waiting [], refused [a b c d]"},
		{name: "413", take: func(context.Context, io.Reader, otlplogs.Keep) otlplogs.Answer {
			return otlplogs.Answer{Status: 413}
		}, after: "waiting [], refused [a b c d]", rest: minute, end: "waiting [], refused [a b c d]"},
	} {
		t.Run(c.name, func(t *testing.T) {
			reports := usage.NewReports(&memory.Store{})
			var mu sync.Mutex
			answers := c.take
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				now := answers
				mu.Unlock()
				got := now(r.Context(), r.Body, keepFor(reports))
				if got.Err != nil && strings.Contains(got.Err.Error(), "private") {
					t.Errorf("the log gets %v", got.Err)
				}
				got.Write(w)
			}))
			defer server.Close()
			q := &queue{events: map[string]local.Event{}}
			for i, id := range []string{"a", "b", "c", "d"} {
				total := int64(10 + i)
				if id == c.bad {
					total = -1
				}
				q.waiting = append(q.waiting, id)
				q.events[id] = local.Event{ID: id, Name: local.EventTokens, Time: week.From, Attributes: map[string]any{
					"service": "claude", "account.kind": "personal", "tokens.total": total, "tokens.complete": true,
				}}
			}
			rests := make(clock)
			senders := send.New(ctx, rests, func(string, ...any) {})
			defer senders.Close()
			name := send.Name{Org: "org", Endpoint: server.URL}
			senders.Keep(map[send.Name]local.Person{name: ann}, func(send.Name) (send.Ports, error) {
				exporter, err := otlphttp.New(server.URL, time.Now)
				return send.Ports{Queue: q, Tokens: signIn{}, Exporter: exporter}, err
			})
			first := rests.next(t)
			if got := q.look(); got != c.after || first.long < c.rest {
				t.Errorf("then %s for %v, want %s for %v", got, first.long, c.after, c.rest)
			}
			mu.Lock()
			answers = take
			mu.Unlock()
			first.end <- time.Now()
			if rests.next(t); q.look() != c.end {
				t.Errorf("at the end %s, want %s", q.look(), c.end)
			}
			// What is good is there once, however often it came.
			want := map[string]int64{none: 46, onlyB: 35}[c.end]
			got, err := usagetest.AskPeople(ctx, reports, usage.Question{May: usage.Filter{All: true}, In: week})
			if err != nil {
				t.Fatal(err)
			}
			if sum := int64(0); want > 0 {
				for _, u := range got.Tokens {
					sum += u.Counts[usage.Total]
				}
				if sum != want {
					t.Errorf("the sum is %d, want %d", sum, want)
				}
			} else if len(got.People) != 0 {
				t.Errorf("something is kept: %+v", got)
			}
		})
	}
}

// rc.1 makes a request smaller only after a 413, and it has to see that answer: after a
// connection that is cut it would send the same request for ever.
func TestTheSenderSplitsWhatIsTooLarge(t *testing.T) {
	for name, limit := range map[string]func(http.ResponseWriter, *http.Request) io.Reader{
		"the limit of this package": func(_ http.ResponseWriter, r *http.Request) io.Reader { return r.Body },
		"the limit of a server": func(w http.ResponseWriter, r *http.Request) io.Reader {
			return http.MaxBytesReader(w, r.Body, otlplogs.MaxBody)
		},
	} {
		t.Run(name, func(t *testing.T) {
			reports := usage.NewReports(&memory.Store{})
			var mu sync.Mutex
			var answers []int
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got := take(r.Context(), limit(w, r), keepFor(reports))
				mu.Lock()
				answers = append(answers, got.Status)
				mu.Unlock()
				got.Write(w)
			}))
			defer server.Close()
			q := &queue{events: map[string]local.Event{}}
			for id, size := range map[string]int{"a": 5 << 20, "b": 5 << 20, "c": 5 << 20, "huge": otlplogs.MaxBody} {
				q.events[id] = local.Event{ID: id, Name: local.EventTokens, Time: week.From, Attributes: map[string]any{
					"service": "claude", "account.kind": "personal", "tokens.total": 1, "tokens.complete": true, "plan": strings.Repeat("x", size),
				}}
			}
			q.waiting = []string{"a", "b", "huge", "c"}
			rests := make(clock)
			senders := send.New(ctx, rests, func(string, ...any) {})
			defer senders.Close()
			senders.Keep(map[send.Name]local.Person{{Org: "org", Endpoint: server.URL}: ann}, func(send.Name) (send.Ports, error) {
				exporter, err := otlphttp.New(server.URL, time.Now)
				return send.Ports{Queue: q, Tokens: signIn{}, Exporter: exporter}, err
			})
			// It rests a minute only when nothing waits, and less after a failure.
			rest := rests.next(t)
			mu.Lock()
			defer mu.Unlock()
			if got := q.look(); got != "waiting [], refused [huge]" || rest.long != time.Minute || slices.ContainsFunc(answers, func(n int) bool { return n != 200 && n != 413 }) {
				t.Errorf("%s, rest %v, answers %v", got, rest.long, answers)
			}
			got, err := usagetest.AskPeople(ctx, reports, usage.Question{May: usage.Filter{All: true}, In: week})
			if err != nil || len(got.Tokens) != 1 || got.Tokens[0].Counts[usage.Total] != 3 {
				t.Errorf("%+v, %v", got, err)
			}
		})
	}
}

func TestTheAnswerToEachRequest(t *testing.T) {
	good := string(recorded(t, "active"))
	many := func(n int) string {
		return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{}` + strings.Repeat(",{}", n-1) + `]}]}]}`
	}
	record := func(name, attributes string) string {
		return `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1798416000000000000","eventName":"herdsman.usage.` + name + `","attributes":[{"key":"event.id","value":{"stringValue":"x"}}` + attributes + `]}]}]}]}`
	}
	const (
		ok  = `200 0 {"partialSuccess":{}}`
		one = `200 0 {"partialSuccess":{"rejectedLogRecords":"1","errorMessage":"some reports cannot be read"}}`
	)
	who := `,{"key":"service","value":{"stringValue":"claude"}},{"key":"account.kind","value":{"stringValue":"company"}}`
	for _, c := range []struct{ name, body, want string }{
		{"the doctor's question", `{"resourceLogs":[]}`, ok},
		{"nothing at all", `{}`, ok},
		{"null for the resources", `{"resourceLogs":null}`, ok},
		{"null", ` null `, `400 0 `},
		{"a list", `[]`, `400 0 `},
		{"a value of two types", record("tokens", who+`,{"key":"tokens.total","value":{"stringValue":"x","intValue":"5"}}`), one},
		{"a value with bytes too", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":"5","bytesValue":"YQ=="}}`), one},
		{"a value with an array too", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":"5","arrayValue":{"values":[]}}}`), one},
		{"a value with a list too", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":"5","kvlistValue":{}}}`), one},
		{"a value with null too", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":"5","bytesValue":null}}`), ok},
		{"another value of two types", record("tokens", who+`,{"key":"tokens.complete","value":{"doubleValue":1,"boolValue":true}}`), one},
		{"a report", good, ok},
		{"spaces in all places", regexp.MustCompile(`[{}\[\],:]`).ReplaceAllString(record("active", ""), " \n$0\t\r "), ok},
		{"a key in escapes", strings.Replace(good, `"eventName"`, `"\u0065vent\u004eame"`, 1), ok},
		{"a key in escapes only", strings.Replace(good, `"eventName"`, `"\u0065\u0076\u0065\u006e\u0074\u004e\u0061\u006d\u0065"`, 1), ok},
		{"an escape in another key", strings.Replace(good, `"eventName"`, `"\u0065ventname"`, 1), one},
		{"signs of JSON in texts", record("active", `,{"key":"a]}\"{[\\","value":{"stringValue":"\\\"}],[{:"}},{"key":"b","value":{"kvlistValue":{"values":[[{"x":"]"}],[]]}}}`), ok},
		{"a record twice in one object", strings.Replace(good, `"eventName":`, `"eventName":"x","eventName":`, 1), ok},
		{"a letter that is no UTF-8", strings.Replace(good, "event.id", "event.id\xff", 1), `400 0 `},
		{"numbers in the place of records", `{"resourceLogs":[{"scopeLogs":[{"logRecords":[1,null,"x",[],true]}]}]}`, `200 0 {"partialSuccess":{"rejectedLogRecords":"5","errorMessage":"some reports cannot be read"}}`},
		{"attributes that are no list", strings.Replace(record("active", ""), `"attributes":[`, `"attributes":{},"x":[`, 1), one},
		{"attributes that are numbers", record("active", ",1"), one},
		{"a value that is a number", record("tokens", who+`,{"key":"tokens.total","value":5}`), one},
		{"spaces to the limit", good + strings.Repeat(" ", otlplogs.MaxBody-len(good)), ok},
		{"one byte more", good + strings.Repeat(" ", otlplogs.MaxBody+1-len(good)), `413 0 `},
		{"1,000 records", many(1000), `200 0 {"partialSuccess":{"rejectedLogRecords":"1000","errorMessage":"some reports cannot be read"}}`},
		{"1,001 records", many(1001), `413 0 `},
		{"1,001 records in two scopes", `{"resourceLogs":[{"scopeLogs":[{"logRecords":[{}` + strings.Repeat(",{}", 500) + `]},{"logRecords":[{}` + strings.Repeat(",{}", 499) + `]}]}]}`, `413 0 `},
		{"101 resources", `{"resourceLogs":[{}` + strings.Repeat(",{}", 100) + `]}`, `413 0 `},
		{"no JSON", good[:len(good)-1], `400 0 `},
		{"no text", "", `400 0 `},
		{"another shape", `{"resourceLogs":{}}`, `400 0 `},
		{"another shape of scopes", `{"resourceLogs":[{"scopeLogs":{}}]}`, `400 0 `},
		{"another shape of records", `{"resourceLogs":[{"scopeLogs":[{"logRecords":5}]}]}`, `400 0 `},
		{"another event", strings.Replace(good, "usage.active", "usage.other", 1), one},
		{"no name", strings.Replace(good, "eventName", "name", 1), one},
		{"no time", strings.Replace(good, "timeUnixNano", "time", 1), one},
		{"no id", strings.Replace(good, "event.id", "id", 1), one},
		{"two ids", strings.Replace(good, `"attributes":[{"key":"event.id"`, `"attributes":[{"key":"event.id","value":{"stringValue":"x"}},{"key":"event.id"`, 2), one},
		{"100 attributes", record("active", uniques(99)), ok},
		{"101 attributes", record("active", uniques(100)), one},
		{"a limit", record("limit", who), ok},
		{"tokens", record("tokens", who), ok},
		{"tokens without a service", record("tokens", ""), one},
		{"a count that is a text", record("tokens", who+`,{"key":"tokens.total","value":{"stringValue":"5"}}`), one},
		{"a count that is too long", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":"99999999999999999999"}}`), one},
		{"a count as a number", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":5}}`), ok},
		{"a count with a fraction", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":5.5}}`), one},
		{"a count that is too long, as a number", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":99999999999999999999}}`), one},
		{"a count with zeros before it", record("tokens", who+`,{"key":"tokens.total","value":{"intValue":"007"}}`), one},
		{"complete as a text", record("tokens", who+`,{"key":"tokens.complete","value":{"stringValue":"true"}}`), one},
		{"a window that is too long", record("limit", who+`,{"key":"limit.window_seconds","value":{"intValue":"9223372037"}}`), one},
		{"a window that is negative", record("limit", who+`,{"key":"limit.window_seconds","value":{"intValue":"-1"}}`), one},
		{"a reset that is no time", record("limit", who+`,{"key":"limit.resets_at","value":{"stringValue":"soon"}}`), one},
		{"a percentage that is a text", record("limit", who+`,{"key":"limit.used_percent","value":{"stringValue":"5"}}`), one},
		{"a percentage without a fraction", record("limit", who+`,{"key":"limit.used_percent","value":{"intValue":"5"}}`), ok},
	} {
		got := httptest.NewRecorder()
		take(ctx, strings.NewReader(c.body), keepFor(usage.NewReports(&memory.Store{}))).Write(got)
		if text := fmt.Sprintf("%d %d %s", got.Code, len(got.Header()["Retry-After"]), got.Body); text != c.want {
			t.Errorf("%s: %s, want %s", c.name, text, c.want)
		}
	}
	later := httptest.NewRecorder()
	otlplogs.Later(errors.New("x")).Write(later)
	if later.Code != 503 || later.Header().Get("Retry-After") != "30" || later.Body.Len() != 0 {
		t.Errorf("later: %d %v %s", later.Code, later.Header(), later.Body)
	}
}

// 2^53+1 is the first whole number that a number with a fraction cannot hold.
func TestAWholeNumberStaysExact(t *testing.T) {
	for _, written := range []string{`"9007199254740993"`, `9007199254740993`} {
		raw := bytes.Replace(recorded(t, "tokens"), []byte(`"11595"`), []byte(written), 1)
		reports, unreadable, err := otlplogs.Decode(raw)
		if err != nil || unreadable != 0 || len(reports) != 1 {
			t.Fatalf("%s: %d reports, %d unreadable, %v", written, len(reports), unreadable, err)
		}
		if got := reports[0].Fact.(usage.Tokens).Counts[usage.Total]; got != 1<<53+1 {
			t.Errorf("%s is read as %d", written, got)
		}
	}
}

// The limit counts the records of all scopes, and stops the reading and not only the
// request: this one has two and a half million.
func TestTheLimitOfRecordsBoundsTheWork(t *testing.T) {
	scope := `{"logRecords":[{}` + strings.Repeat(",{}", 999) + `]}`
	resource := `{"scopeLogs":[` + scope + strings.Repeat(","+scope, 24) + `]}`
	raw := []byte(`{"resourceLogs":[` + resource + strings.Repeat(","+resource, 99) + `]}`)
	if len(raw) > otlplogs.MaxBody {
		t.Fatalf("the request has %d bytes", len(raw))
	}
	if n := testing.AllocsPerRun(1, func() {
		if _, _, err := otlplogs.Decode(raw); !errors.Is(err, otlplogs.ErrTooLarge) {
			t.Error(err)
		}
	}); n > 50_000 {
		t.Errorf("the request makes %v allocations", n)
	}
}

func TestTheLogGetsNothingOfTheRequest(t *testing.T) {
	const id = "83330033f99cfe6f9c218027e0849eb9df4fa8da35c6e1ac8fee1c78940d8d64"
	body := recorded(t, "active")
	if !bytes.Contains(body, []byte(id)) {
		t.Fatal("the recording has another id")
	}
	for name, keep := range map[string]otlplogs.Keep{
		"an error": func(_ context.Context, r []usage.Report) (int, error) {
			return 0, errors.New("cannot write " + r[0].ID)
		},
		"a panic": func(_ context.Context, r []usage.Report) (int, error) { panic("cannot write " + r[0].ID) },
		"a no":    func(_ context.Context, r []usage.Report) (int, error) { return 1, nil },
	} {
		if got := take(ctx, bytes.NewReader(body), keep); got.Err == nil || strings.Contains(got.Err.Error()+string(got.Body), id) {
			t.Errorf("%s: %v %s", name, got.Err, got.Body)
		}
	}
	for name, raw := range map[string][]byte{"a shape": []byte(`{"resourceLogs":"` + id + `"}`), "a break": body[:len(body)-1]} {
		if got := take(ctx, bytes.NewReader(raw), nil); got.Status != 400 || strings.Contains(got.Err.Error(), id) {
			t.Errorf("%s: %d %v", name, got.Status, got.Err)
		}
	}
}

func TestALongNameIsReadWhole(t *testing.T) {
	name := strings.Repeat("x", 1000) + "1"
	reports, unreadable, err := otlplogs.Decode(bytes.Replace(recorded(t, "limits"), []byte("five_hour"), []byte(name), 1))
	if err != nil || unreadable != 0 || reports[0].Fact.(usage.Limit).Name != name || reports[0].Check() != nil {
		t.Errorf("%d unreadable, %v, %.400v", unreadable, err, reports)
	}
}

func TestALimitThatDoesNotApply(t *testing.T) {
	recording := string(recorded(t, "limits"))
	for state, want := range map[string]bool{"reported": true, "not_reported": true, "not_applicable": false} {
		reports, unreadable, err := otlplogs.Decode([]byte(strings.ReplaceAll(recording, `"reported"`, `"`+state+`"`)))
		if err != nil || unreadable != 0 || len(reports) != 6 {
			t.Fatalf("%s: %d reports, %d unreadable, %v", state, len(reports), unreadable, err)
		}
		if got := reports[0].Fact.(usage.Limit).Applies; got != want {
			t.Errorf("%s: applies is %v", state, got)
		}
	}
}

func uniques(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, `,{"key":"k%d","value":{}}`, i)
	}
	return b.String()
}

// Whatever comes, the decoder returns, stays within its limits, and takes nothing that
// the reader of the local report would not take as the same fact. That one refuses long
// names and very large numbers, which count here.
func FuzzDecode(f *testing.F) {
	for _, name := range kinds {
		f.Add(recorded(f, name))
	}
	f.Add([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1","eventName":"herdsman.usage.limit","attributes":[{"key":"limit.used_percent","value":{"doubleValue":-0}}]}]}]}]}`))
	f.Add([]byte(`{"resourceLogs":[{"scopeLogs":[{"logRecords":[{"timeUnixNano":"1","eventName":"herdsman.usage.active","attributes":[{"key":"event.id","value":{"stringValue":"0"},"value":{}}]}]}]}]}`))
	f.Fuzz(func(t *testing.T, raw []byte) {
		reports, unreadable, err := otlplogs.Decode(raw)
		if err != nil {
			if len(reports)+unreadable > 0 {
				t.Fatal("an error with reports")
			}
			return
		}
		if len(reports)+unreadable > 1000 {
			t.Fatalf("%d records", len(reports)+unreadable)
		}
		if repeats(json.NewDecoder(bytes.NewReader(raw))) {
			return // The two readers take another one of two members with one name.
		}
		var kept []report.Event
		line := bytes.Map(func(r rune) rune { // the file has one request on each line
			if r == '\n' || r == '\r' {
				return ' '
			}
			return r
		}, raw)
		if _, err := collectorfile.New(bytes.NewReader(line)).Each(func(e report.Event) { kept = append(kept, e) }); err != nil {
			t.Fatal(err)
		}
		for _, r := range reports {
			if r.Check() != nil || beyond(r.Fact) {
				continue
			}
			i := slices.IndexFunc(kept, func(e report.Event) bool { return e.ID == r.ID && e.Time.Equal(r.Time) && same(e.Fact, r.Fact) })
			if i < 0 {
				t.Fatalf("%+v is not in %+v", r, kept)
			}
			kept = kept[i+1:] // They come in the same order.
		}
	})
}

// repeats says whether an object in the next value has two members with one name, which
// JSON gives no meaning. The names are compared as encoding/json does.
func repeats(in *json.Decoder) bool {
	open, err := in.Token()
	if err != nil || open != json.Delim('{') && open != json.Delim('[') {
		return false
	}
	var names []string
	for in.More() {
		if open == json.Delim('{') {
			name, err := in.Token()
			if err != nil {
				return false
			}
			text := name.(string)
			if slices.ContainsFunc(names, func(other string) bool { return strings.EqualFold(text, other) }) {
				return true
			}
			names = append(names, text)
		}
		if repeats(in) {
			return true
		}
	}
	_, _ = in.Token()
	return false
}

func beyond(f usage.Fact) bool {
	switch f := f.(type) {
	case usage.Limit:
		return len(f.Name) > 320
	case usage.Tokens:
		for _, n := range f.Counts {
			if n > 1<<50 {
				return true
			}
		}
	}
	return false
}

func same(a report.Fact, b usage.Fact) bool {
	switch b := b.(type) {
	case usage.Active:
		return a == report.Active{}
	case usage.Limit:
		a, ok := a.(report.Limit)
		return ok && a.Service == b.Service && a.Company == (b.Account == usage.Company) && a.Name == b.Name && a.Window == b.Window &&
			(a.Used == nil) == (b.Used == nil) && (a.Used == nil || *a.Used == *b.Used) && a.ResetsAt.Equal(b.ResetsAt) && a.Applies == b.Applies
	case usage.Tokens:
		a, ok := a.(report.Tokens)
		if !ok || a.Service != b.Service || a.Personal != (b.Account == usage.Personal) || a.Complete != b.Complete || len(a.Counts) != len(b.Counts) {
			return false
		}
		for kind, n := range b.Counts {
			if m, ok := a.Counts[report.Kind(kind)]; !ok || m != n {
				return false
			}
		}
		return true
	}
	return false
}
