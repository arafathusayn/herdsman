package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
)

// usageHarness is a daemon with [usage] settings, on a port of its own.
type usageHarness struct {
	*harness
	mu       sync.Mutex
	settings *configv1.Usage
	broken   error
	log      strings.Builder
	port     int
}

func freePort(t *testing.T) int {
	t.Helper()
	free, err := net.Listen("tcp4", receiver.Host+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer free.Close()
	return free.Addr().(*net.TCPAddr).Port
}

func newUsageHarness(t *testing.T) *usageHarness {
	t.Helper()
	u := &usageHarness{port: freePort(t)}
	enabled, port := true, int32(u.port)
	u.settings = &configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Services: []string{"claude", "codex", "antigravity"}, CompanyAccounts: []string{"claude:org"}}
	u.harness = newAccountHarnessWith(t, func(_ string, cfg *Config) {
		cfg.Log = func(line string) {
			u.mu.Lock()
			defer u.mu.Unlock()
			u.log.WriteString(line + "\n")
		}
		cfg.Usage = func() (*configv1.Usage, error) {
			u.mu.Lock()
			defer u.mu.Unlock()
			return u.settings, u.broken
		}
	})
	return u
}

func (u *usageHarness) signIn(subject string) {
	u.t.Helper()
	if err := store.SignInUsage(u.d.acctDB, store.UsagePerson{Issuer: "https://id.example", Subject: subject, Email: "signed-in@example.com", SignedIn: u.clock.Now()}); err != nil {
		u.t.Fatal(err)
	}
	u.d.checkUsage()
}

func (u *usageHarness) open() bool {
	c, err := net.DialTimeout("tcp4", fmt.Sprintf("%s:%d", receiver.Host, u.port), time.Second)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func (u *usageHarness) logged() string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.log.String()
}

func (u *usageHarness) begin(service string) string {
	u.t.Helper()
	secret, err := u.d.usage.tracker.Begin(service)
	if err != nil {
		u.t.Fatal(err)
	}
	return secret
}

func (u *usageHarness) post(secret, path string, body []byte) int {
	u.t.Helper()
	req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://%s:%d/%s", receiver.Host, u.port, path), bytes.NewReader(body))
	if err != nil {
		u.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(receiver.SessionHeader, secret)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		u.t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func (u *usageHarness) waiting() (out []outbox.Body, raw string) {
	u.t.Helper()
	events, err := store.NextUsageEvents(u.d.acctDB, 100)
	if err != nil {
		u.t.Fatal(err)
	}
	for _, e := range events {
		var b outbox.Body
		if err := json.Unmarshal(e.Body, &b); err != nil {
			u.t.Fatal(err)
		}
		out, raw = append(out, b), raw+string(e.Body)+"\n"
	}
	return out, raw
}

func TestUsagePortIsOpenOnlyWhenItIsWanted(t *testing.T) {
	u := newUsageHarness(t)
	if u.open() {
		t.Fatal("open with nobody signed in")
	}
	u.signIn("ada")
	if !u.open() {
		t.Fatal("not open for a person who is signed in")
	}
	secret := u.begin("claude")

	u.mu.Lock()
	u.broken = errors.New("a wrong key")
	u.mu.Unlock()
	u.d.checkUsage()
	if u.open() || !strings.Contains(u.d.usage.problem, "a wrong key") {
		t.Errorf("settings that cannot be read: problem %q", u.d.usage.problem)
	}
	u.mu.Lock()
	u.broken = nil
	u.mu.Unlock()
	u.d.checkUsage()
	if u.d.usage.problem != "" || u.post(secret, "line", usagetest.ClaudeLine("x", 1, u.clock.Now())) != http.StatusOK {
		t.Error("the session did not live on")
	}

	if err := store.SignOutUsage(u.d.acctDB); err != nil {
		t.Fatal(err)
	}
	u.d.checkUsage()
	if u.open() {
		t.Error("open after the sign-out")
	}
	u.signIn("bob")
	if got := u.post(secret, "line", []byte("{}")); got != http.StatusNotFound {
		t.Errorf("the session of the person before: %d", got)
	}
	u.mu.Lock()
	off := false
	u.settings = &configv1.Usage{Enabled: &off, ReceiverPort: u.settings.ReceiverPort}
	u.mu.Unlock()
	u.d.checkUsage()
	if u.open() {
		t.Error("open although it is switched off")
	}
}

func TestUsagePortThatIsTaken(t *testing.T) {
	u := newUsageHarness(t)
	other, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", receiver.Host, u.port))
	if err != nil {
		t.Fatal(err)
	}
	u.signIn("ada")
	u.d.checkUsage()
	if !strings.Contains(u.d.usage.problem, "cannot open its port") || strings.Count(u.logged(), "cannot open its port") != 1 {
		t.Errorf("problem %q, log %s", u.d.usage.problem, u.logged())
	}
	_ = other.Close()
	u.d.checkUsage()
	if u.d.usage.problem != "" || !u.open() {
		t.Errorf("still not open: %q", u.d.usage.problem)
	}
}

// What the tools send besides the numbers must not be anywhere afterwards.
func TestUsageKeepsNothingPrivate(t *testing.T) {
	const marker = "PLANTED-7f3a"
	u := newUsageHarness(t)
	u.signIn("ada")
	for _, service := range []string{"claude", "antigravity"} {
		if err := store.SetUsagePersonal(u.d.acctDB, service, true); err != nil {
			t.Fatal(err)
		}
	}
	// plant puts the marker beside every field of an object.
	plant := func(raw []byte) []byte {
		var top map[string]any
		if err := json.Unmarshal(raw, &top); err != nil {
			t.Fatal(err)
		}
		top["email"], top["cwd"], top["prompt"] = marker+"@example.com", "/home/"+marker, marker+" a prompt"
		top["workspace"], top["model"] = map[string]any{"dir": marker}, map[string]any{"id": marker}
		raw, _ = json.Marshal(top)
		return raw
	}
	now := u.clock.Now()
	point := func(session, account string, count int64) usagetest.Point {
		return usagetest.Point{Session: session, Account: account, Kind: "input", Count: count, Start: now, End: now.Add(time.Duration(count)), Extra: map[string]string{
			"user.email": marker + "@example.com", "user.account_uuid": marker, "terminal.type": marker, "prompt": marker}}
	}
	claude, codex, agy := u.begin("claude"), u.begin("codex"), u.begin("antigravity")
	for i, sent := range []struct {
		secret, path string
		body         []byte
	}{
		{claude, "line", plant(usagetest.ClaudeLine("session-"+marker, 42, now.Add(time.Hour)))},
		{claude, "v1/metrics", plant(usagetest.Claude(point("session-"+marker, "org", 5)))},
		{claude, "v1/metrics", plant(usagetest.Claude(point("other-"+marker, "home-"+marker, 6)))},
		{codex, "v1/metrics", plant(usagetest.Codex(1, usagetest.Point{Kind: "total", Count: 7, Start: now, End: now, Extra: map[string]string{"model": marker}}))},
		{agy, "line", plant(usagetest.Antigravity("agy-"+marker, 0, 0, 0))},
		{agy, "line", plant(usagetest.Antigravity("agy-"+marker, 8, 100, 8))},
	} {
		if got := u.post(sent.secret, sent.path, sent.body); got != http.StatusOK {
			t.Fatalf("request %d: %d", i, got)
		}
	}
	if got := u.post(claude, "line", []byte(marker)); got != http.StatusBadRequest {
		t.Errorf("malformed: %d", got)
	}

	events, bodies := u.waiting()
	names := map[string]int{}
	for _, e := range events {
		names[e.Name]++
	}
	// Codex's personal use is not switched on.
	if names["herdsman.usage.active"] != 1 || names["herdsman.usage.limit"] != 1 || names["herdsman.usage.tokens"] != 2 || !strings.Contains(bodies, `"tokens.total":108`) {
		t.Errorf("waiting: %s", bodies)
	}

	// places lists where a text is: in the database files, the log or a body.
	places := func(text string) (found []string) {
		_, bodies := u.waiting()
		if strings.Contains(bodies, text) {
			found = append(found, "body")
		}
		if strings.Contains(u.logged(), text) {
			found = append(found, "log")
		}
		err := filepath.WalkDir(u.dir, func(path string, e os.DirEntry, err error) error {
			if err != nil || !e.Type().IsRegular() {
				return err
			}
			raw, err := os.ReadFile(path)
			if err == nil && bytes.Contains(raw, []byte(text)) {
				found = append(found, filepath.Base(path))
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, private := range []string{marker, claude, codex, agy} {
		if found := places(private); len(found) > 0 {
			t.Errorf("%.12s... is in %v", private, found)
		}
	}
	// A leak on purpose shows that the search finds one in each place.
	if err := store.PutUsageEvent(u.d.acctDB, "leak", []byte(`{"name":"`+marker+`"}`)); err != nil {
		t.Fatal(err)
	}
	u.d.logf("%s", marker)
	if found := fmt.Sprint(places(marker)); !strings.Contains(found, "body") || !strings.Contains(found, "log") || !strings.Contains(found, "account.db") {
		t.Errorf("the search misses a leak: %s", found)
	}
}

// A request that is under way when reporting is switched off is not read under
// the settings after it, in which no account is the organisation's.
func TestUsageThatIsSwitchedOffMeanwhile(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	if err := store.SetUsagePersonal(u.d.acctDB, "claude", true); err != nil {
		t.Fatal(err)
	}
	secret, now := u.begin("claude"), u.clock.Now()
	raw := usagetest.Claude(usagetest.Point{Session: "x", Account: "org", Kind: "input", Count: 43, Start: now, End: now})
	c, err := net.Dial("tcp4", net.JoinHostPort(receiver.Host, fmt.Sprint(u.port)))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "POST /v1/metrics HTTP/1.1\r\nHost: x\r\nX-Herdsman-Session: %s\r\nContent-Type: application/json\r\nExpect: 100-continue\r\nContent-Length: %d\r\n\r\n", secret, len(raw))
	if _, err := io.ReadFull(c, make([]byte, len("HTTP/1.1 100 Continue\r\n\r\n"))); err != nil {
		t.Fatal(err) // The body is being read now.
	}
	u.mu.Lock()
	off := false
	u.settings = &configv1.Usage{Enabled: &off, Services: u.settings.Services, ReceiverPort: u.settings.ReceiverPort}
	u.mu.Unlock()
	checked := make(chan struct{})
	go func() { u.d.checkUsage(); close(checked) }()
	for u.open() {
		time.Sleep(5 * time.Millisecond)
	}
	_, _ = c.Write(raw)
	<-checked
	if _, bodies := u.waiting(); strings.Contains(bodies, "tokens") {
		t.Errorf("waiting: %s", bodies)
	}
}
