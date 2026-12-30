package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	local "github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/send"
	"github.com/arafathusayn/herdsman/internal/usage/send/otlphttp"
	"github.com/arafathusayn/herdsman/internal/usage/send/storequeue"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
)

const googleClient = "1-a.apps.googleusercontent.com"

// recordedReport is the body of a request that the released 1.0.0-rc.1 sent.
func recordedReport(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "cloud", "adapter", "otlplogs", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// sendRecorded sends such a request with the headers that rc.1 gives it.
func sendRecorded(t *testing.T, address, token, name string) (int, string) {
	t.Helper()
	return sendBody(t, address, token, bytes.NewReader(recordedReport(t, name)))
}

func sendBody(t *testing.T, address, token string, body io.Reader) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, address+"/v1/logs", body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := http.DefaultClient
	if during, ok := body.(*lateBody); ok {
		req.Header.Set("Expect", "100-continue")
		req.ContentLength = int64(during.Len())
		client = &http.Client{Transport: &http.Transport{ExpectContinueTimeout: time.Minute, DisableKeepAlives: true}}
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	text, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(text)
}

// lateBody does something when the Cloud asks for the body. It has let the sender in by then.
type lateBody struct {
	*bytes.Reader
	once sync.Once
	do   func()
}

func (b *lateBody) Read(p []byte) (int, error) { b.once.Do(b.do); return b.Reader.Read(p) }

// WriteTo hides the one of the reader, which would not call Read.
func (b *lateBody) WriteTo(w io.Writer) (int64, error) { b.once.Do(b.do); return b.Reader.WriteTo(w) }

// used is what somebody sees of the day of the recordings: the tokens of each person, by
// their address, and the sum of all if there is one.
func (c *computer) used(emails map[string]string) string {
	c.t.Helper()
	res, err := c.Usage.ListPeopleUsage(c.t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: &cloudv1beta1.Period{FirstDay: "2026-12-28", LastDay: "2026-12-28"}})
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	sum := func(who string, uses []*cloudv1beta1.Use) {
		for _, u := range uses {
			raw, err := json.Marshal([]any{who, u.GetService(), u.GetAccount().String(), u.GetTokens().GetTotal(), u.GetComplete()})
			if err != nil {
				c.t.Fatal(err)
			}
			out = append(out, string(raw))
		}
	}
	for _, p := range res.GetPeople() {
		if len(p.GetLimits()) != 4 {
			c.t.Errorf("%s has the limits %v", emails[p.GetPersonId()], p.GetLimits())
		}
		sum(emails[p.GetPersonId()], p.GetUses())
	}
	sum("all", res.GetTotal())
	return strings.Join(out, " ")
}

// reporter is the part of rc.1 that sends, with its real queue. It rests until go.
type reporter struct {
	t     *testing.T
	db    store.Conn
	name  send.Name
	token chan string // the present token
	rests chan chan time.Time
	rest  chan time.Time
}

func (r *reporter) Now() time.Time { return time.Now() }

func (r *reporter) After(time.Duration) <-chan time.Time {
	end := make(chan time.Time, 1)
	r.rests <- end
	return end
}

func (r *reporter) Token(context.Context, string) (send.Token, error) {
	token := <-r.token
	r.token <- token
	return send.Token{Value: token, Person: rc1Person}, nil
}

var rc1Person = local.Person{Issuer: "https://accounts.google.com", Subject: "sub-of-bob"}

func newReporter(t *testing.T, address, token string) *reporter {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "queue")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(folder, "a.db"), store.Writer, store.KindAccount)
	if err != nil {
		t.Fatal(err)
	}
	r := &reporter{t: t, db: db, name: send.Name{Org: "org", Endpoint: address}, token: make(chan string, 1), rests: make(chan chan time.Time, 9)}
	r.token <- token
	if err := store.SignInUsage(db, r.name.Org, store.UsagePerson{Issuer: rc1Person.Issuer, Subject: rc1Person.Subject, SignedIn: time.Now()}); err != nil {
		t.Fatal(err)
	}
	senders := send.New(context.Background(), r, func(string, ...any) {})
	t.Cleanup(func() { senders.Close(); _ = db.Close() })
	senders.Keep(map[send.Name]local.Person{r.name: rc1Person}, func(name send.Name) (send.Ports, error) {
		exporter, err := otlphttp.New(name.Endpoint, time.Now)
		return send.Ports{Queue: storequeue.New(db, name), Tokens: r, Exporter: exporter}, err
	})
	r.wait()
	return r
}

func (r *reporter) wait() {
	r.t.Helper()
	select {
	case r.rest = <-r.rests:
	case <-time.After(30 * time.Second):
		r.t.Fatal("the sender does not come to rest")
	}
}

// goes lets the sender try once more, with this token, and gives what still waits then.
func (r *reporter) goes(token string) int {
	r.t.Helper()
	<-r.token
	r.token <- token
	r.rest <- time.Now()
	r.wait()
	waiting, err := storequeue.New(r.db, r.name).Waiting()
	if err != nil {
		r.t.Fatal(err)
	}
	return waiting
}

func (r *reporter) put(id string, tokens int64) {
	r.t.Helper()
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	if err := usagetest.Queue(outbox.New(r.db, r.name.Org), local.Rules{Endpoints: []string{r.name.Endpoint}}, "claude", local.Event{ID: id, Name: local.EventTokens, Time: at, Attributes: map[string]any{
		"service": "claude", "account.kind": "personal", "day": "2026-12-28", "tokens.total": tokens, "tokens.input": tokens, "tokens.complete": true,
	}}); err != nil {
		r.t.Fatal(err)
	}
}

// From the request of the released rc.1 to the sums that an admin sees, and what happens to
// the reports of somebody whose access ended.
func TestTheRealProgramTakesReportsOfRC1(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	key, _ := receiptKey(t)
	folder, listen := filepath.Join(t.TempDir(), "cloud"), freePort(t)
	address, where := "http://"+listen, cloudOptions(folder, key)
	args := append(append([]string{"cloud", "init"}, where...), cloudSettings...)
	if out, err := exec.Command(program, append(args, "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run := startCloud(t, program, append(where, "--listen", listen)...)
	var logs strings.Builder
	stop := func() {
		t.Helper()
		if err := run.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := run.Wait(); err != nil {
			t.Errorf("%v\n%s", err, run.log)
		}
		logs.WriteString(run.log.String())
	}
	defer func() {
		if t.Failed() {
			t.Logf("the log:\n%s%s", &logs, run.log)
		}
	}()

	token := func(who string) string { return g.token(googleClient, who+"@example.org", "nonce-of-rc1", g.key) }
	if status, _ := sendRecorded(t, address, token("bob"), "tokens"); status != http.StatusUnauthorized {
		t.Errorf("a token from the first minute of the installation: %d", status)
	}
	g.pass(2 * time.Minute)
	ada, bob, eve := g.computer(address, "ada@example.org"), g.computer(address, "bob@example.org"), g.computer(address, "eve@example.org")
	emails := map[string]string{}
	emails[ada.enter().GetId()] = "ada"

	// bob's computer reports before bob ever signs in to the Cloud.
	first := token("bob")
	for range 2 { // rc.1 sends again what it got no answer for.
		for _, name := range []string{"active", "limits", "tokens"} {
			if status, text := sendRecorded(t, address, first, name); status != http.StatusOK || text != `{"partialSuccess":{}}` {
				t.Errorf("%s: %d %s", name, status, text)
			}
		}
	}
	for what, bad := range map[string]string{"nobody": "", "a session": ada.AccessToken, "another client": g.token("2-b.apps.googleusercontent.com", "bob@example.org", "n", g.key)} {
		if status, _ := sendRecorded(t, address, bad, "tokens"); status != http.StatusUnauthorized {
			t.Errorf("the token of %s: %d", what, status)
		}
	}
	id := bob.enter().GetId()
	emails[id] = "bob"
	emails[eve.enter().GetId()] = "eve"
	const own = `["bob","claude","ACCOUNT_PERSONAL",11595,true]`
	see := func(what, bobs, all string) {
		t.Helper()
		if got := ada.used(emails); got != bobs+" "+all {
			t.Errorf("%s: ada sees %s, want %s %s", what, got, bobs, all)
		}
		if got := eve.used(emails); got != "" {
			t.Errorf("%s: eve sees %s", what, got)
		}
	}
	const sum = `["all","claude","ACCOUNT_PERSONAL",11595,true]`
	see("the first reports", own, sum)
	if got := bob.used(emails); got != own {
		t.Errorf("bob sees %s", got)
	}
	stop()
	run = startCloud(t, program, append(where, "--listen", listen)...)
	see("after a restart", own, sum)

	sender := newReporter(t, address, first)
	sender.put("a", 5)
	if waiting := sender.goes(first); waiting != 0 {
		t.Errorf("%d reports wait while all is well", waiting)
	}
	const more, moreOfAll = `["bob","claude","ACCOUNT_PERSONAL",11600,true]`, `["all","claude","ACCOUNT_PERSONAL",11600,true]`
	see("another report", more, moreOfAll)

	// The end stops the next report. It waits on bob's computer until bob signs in again.
	// It stops also one that the Cloud has let in already.
	body, ended := bytes.Replace(recordedReport(t, "tokens"), []byte("78d55db5"), []byte("88d55db5"), 1), false
	status, _ := sendBody(t, address, first, &lateBody{Reader: bytes.NewReader(body), do: func() {
		_, err := ada.People.EndAccess(t.Context(), &cloudv1beta1.EndAccessRequest{OperationId: cloud.NewOperation(), PersonId: id})
		if ended = err == nil; !ended {
			t.Error(err)
		}
	}})
	if status != http.StatusUnauthorized || !ended || bytes.Equal(body, recordedReport(t, "tokens")) {
		t.Errorf("a report that began before the end: %d, ended %v", status, ended)
	}
	if status, _ := sendRecorded(t, address, first, "tokens"); status != http.StatusUnauthorized {
		t.Errorf("a report after the end: %d", status)
	}
	sender.put("b", 30)
	if waiting := sender.goes(first); waiting != 1 {
		t.Errorf("%d reports wait after the end", waiting)
	}
	if waiting := sender.goes(token("bob")); waiting != 1 {
		t.Errorf("%d reports wait in the minute after the end, with a new token", waiting)
	}
	see("after the end", more, moreOfAll)
	g.pass(2 * time.Minute)
	if waiting := sender.goes(token("bob")); waiting != 0 {
		t.Errorf("%d reports wait after another sign-in", waiting)
	}
	const most, mostOfAll = `["bob","claude","ACCOUNT_PERSONAL",11630,true]`, `["all","claude","ACCOUNT_PERSONAL",11630,true]`
	see("after another sign-in", most, mostOfAll)

	// Nothing helps somebody who was removed, and what they have not sent yet still waits.
	if _, err := ada.People.RemovePerson(t.Context(), &cloudv1beta1.RemovePersonRequest{OperationId: cloud.NewOperation(), PersonId: id}); err != nil {
		t.Fatal(err)
	}
	g.pass(2 * time.Minute)
	sender.put("c", 100)
	if status, _ := sendRecorded(t, address, token("bob"), "tokens"); status != http.StatusForbidden {
		t.Errorf("a report of somebody who was removed: %d", status)
	}
	if waiting := sender.goes(token("bob")); waiting != 1 {
		t.Errorf("%d reports wait after the removal", waiting)
	}
	see("after the removal", most, mostOfAll)
	stop()

	for _, not := range []string{first, "@example.org", "sub-of-", id, "five_hour", "11595"} {
		if strings.Contains(logs.String(), not) {
			t.Errorf("the log has %q", not)
		}
	}
	isNowhere(t, folder, []string{first})
}
