package daemon

import (
	"bytes"
	"crypto/rand"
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
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/usage"
	"github.com/arafathusayn/herdsman/internal/usage/outbox"
	"github.com/arafathusayn/herdsman/internal/usage/receiver"
	"github.com/arafathusayn/herdsman/internal/usage/usagetest"
	"github.com/arafathusayn/herdsman/sdk/config"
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

// portsTaken counts the ports that this test process has given out.
var portsTaken atomic.Uint32

// freePort gives a port that no other test gets. It stays below the ports that
// a system hands out for port 0 (from 32768 on Linux, from 49152 on macOS), or a
// server of a parallel test could take it before the daemon opens it. Test processes
// that run side by side have neighbouring numbers, and begin a thousand ports apart.
func freePort(t *testing.T) int {
	t.Helper()
	const first, count = 20000, 12000
	for range 100 {
		port := first + int((uint32(os.Getpid())*1009+portsTaken.Add(1))%count)
		free, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", receiver.Host, port))
		if err == nil {
			free.Close()
			return port
		}
	}
	t.Fatal("no free port")
	return 0
}

// usageOrg is an organisation that reports go to.
func usageOrg(services ...string) *configv1.UsageOrg {
	issuer, client := "https://id.example", "herdsman"
	return &configv1.UsageOrg{Endpoints: []string{"https://a.example", "https://b.example"}, Services: services, CompanyAccounts: []string{"claude:org"},
		Issuer: &issuer, ClientId: &client, RequiredClaims: map[string]string{"hd": "example.org"}}
}

// signInFor signs somebody in as a sign-in would.
func signInFor(t testing.TB, d *Daemon, name string, org *configv1.UsageOrg, subject string) {
	t.Helper()
	p, err := d.providerOf(org)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SignInUsage(d.acctDB, name, store.UsagePerson{Issuer: p.Issuer, Subject: subject, Email: "signed-in@example.com", Client: p.Client(), SignIn: rand.Text(), SignedIn: d.now()}); err != nil {
		t.Fatal(err)
	}
	d.checkUsage()
}

// agreeFor says yes to the reports about a personal account, as the person would.
func agreeFor(t testing.TB, d *Daemon, org, service string, addresses ...string) {
	t.Helper()
	box := outbox.New(d.acctDB, org)
	_, signIn, err := box.Consents()
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Agree(service, addresses, usage.Revision(signIn, addresses)); err != nil {
		t.Fatal(err)
	}
}

func newUsageHarness(t *testing.T, edit ...func(*Config)) *usageHarness {
	t.Helper()
	u := &usageHarness{port: freePort(t)}
	enabled, port := true, int32(u.port)
	u.settings = &configv1.Usage{Enabled: &enabled, ReceiverPort: &port, Orgs: map[string]*configv1.UsageOrg{"acme": usageOrg("claude", "codex", "antigravity")}}
	u.harness = newAccountHarnessWith(t, func(_ string, cfg *Config) {
		cfg.HoldUsage = true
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
		for _, change := range edit {
			change(cfg)
		}
	})
	return u
}

func (u *usageHarness) signIn(subject string) {
	u.t.Helper()
	signInFor(u.t, u.d, "acme", usageOrg(), subject)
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
	secret, err := u.d.usage.group.Reserve(service)
	if err == nil {
		err = u.d.usage.group.Confirm(usage.KeyOf(secret), u.clock.Now())
	}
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
	events, err := store.NextUsageEvents(u.d.acctDB, store.UsageQueue{Org: "acme", Endpoint: "https://a.example"}, 100)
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

	if err := store.SignOutUsage(u.d.acctDB, "acme"); err != nil {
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
		agreeFor(t, u.d, "acme", service, "https://a.example", "https://b.example")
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
	if err := store.PutUsageEvent(u.d.acctDB, store.UsageQueue{Org: "acme", Endpoint: "https://a.example"}, "leak", []byte(`{"name":"`+marker+`"}`)); err != nil {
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
	agreeFor(t, u.d, "acme", "claude", "https://a.example", "https://b.example")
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
	u.settings = &configv1.Usage{Enabled: &off, Orgs: u.settings.Orgs, ReceiverPort: u.settings.ReceiverPort}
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

// Each organisation gets its own accounts, at each of its addresses. A sign-in
// that ended stops new reports and keeps what waits.
func TestUsageForTwoOrganisations(t *testing.T) {
	u := newUsageHarness(t)
	other := usageOrg("claude")
	other.Endpoints, other.CompanyAccounts = []string{"https://other.example"}, []string{"claude:theirs", "claude:theirs-too"}
	u.mu.Lock()
	u.settings = &configv1.Usage{Enabled: u.settings.Enabled, ReceiverPort: u.settings.ReceiverPort, Orgs: map[string]*configv1.UsageOrg{"acme": u.settings.Orgs["acme"], "other": other}}
	u.mu.Unlock()
	u.signIn("ada")
	signInFor(t, u.d, "other", other, "ada-there")
	secret, at := u.begin("claude"), u.clock.Now()
	report := func(account string) {
		t.Helper()
		u.clock.Add(time.Second)
		at = u.clock.Now()
		if got := u.post(secret, "line", usagetest.ClaudeLine(account, 42, at.Add(time.Hour))); got != http.StatusOK {
			t.Fatal(got)
		}
		if got := u.post(secret, "v1/metrics", usagetest.Claude(usagetest.Point{Session: account, Account: account, Kind: "input", Count: 1, Start: at, End: at.Add(time.Millisecond)})); got != http.StatusOK {
			t.Fatal(got)
		}
	}
	limits := func(org, endpoint string) (n int) {
		t.Helper()
		events, err := store.NextUsageEvents(u.d.acctDB, store.UsageQueue{Org: org, Endpoint: endpoint}, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			n += strings.Count(string(e.Body), `"name":"herdsman.usage.limit"`)
		}
		return n
	}
	want := func(when string, a, b, there int) {
		t.Helper()
		if x, y, z := limits("acme", "https://a.example"), limits("acme", "https://b.example"), limits("other", "https://other.example"); x != a || y != b || z != there {
			t.Errorf("%s: %d, %d and %d limits; want %d, %d and %d", when, x, y, z, a, b, there)
		}
	}
	for _, account := range []string{"org", "theirs", "theirs-too"} {
		report(account)
	}
	want("both", 1, 1, 2)

	if err := store.EndUsage(u.d.acctDB, "other"); err != nil {
		t.Fatal(err)
	}
	u.d.checkUsage()
	report("theirs")
	want("after the end of one", 1, 1, 2)

	// Other settings: the person signed in for something else.
	client := "another"
	changed := usageOrg("claude")
	changed.ClientId = &client
	u.mu.Lock()
	u.settings = &configv1.Usage{Enabled: u.settings.Enabled, ReceiverPort: u.settings.ReceiverPort, Orgs: map[string]*configv1.UsageOrg{"acme": changed}}
	u.mu.Unlock()
	u.d.checkUsage()
	if u.open() {
		t.Error("open although nobody signed in for these settings")
	}
	want("after a change", 1, 1, 0) // The other organisation is gone from the settings.
}

// setOrgs changes the organisations in the settings. The daemon has not looked yet.
func (u *usageHarness) setOrgs(orgs map[string]*configv1.UsageOrg) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.settings = &configv1.Usage{Enabled: u.settings.Enabled, ReceiverPort: u.settings.ReceiverPort, Orgs: orgs}
}

// limit sends a reading of an account, past the port, which can be closed.
func (u *usageHarness) limit(secret, account string) error {
	u.t.Helper()
	u.clock.Add(time.Second)
	at := u.clock.Now()
	return errors.Join(
		u.d.usage.group.Line(usage.KeyOf(secret), usagetest.ClaudeLine(account, 42, at.Add(time.Hour))),
		u.d.usage.group.Metrics(usage.KeyOf(secret), usagetest.Claude(usagetest.Point{Session: account, Account: account, Kind: "input", Count: 1, Start: at, End: at.Add(time.Millisecond)})))
}

// queued counts what waits for an address, and the limits in it.
func (u *usageHarness) queued(org, endpoint string) (events, limits int) {
	u.t.Helper()
	waiting, err := store.NextUsageEvents(u.d.acctDB, store.UsageQueue{Org: org, Endpoint: endpoint}, 100)
	if err != nil {
		u.t.Fatal(err)
	}
	for _, e := range waiting {
		limits += strings.Count(string(e.Body), `"name":"herdsman.usage.limit"`)
	}
	return len(waiting), limits
}

// The end of a sign-in counts at once, before the daemon looks at it again.
func TestUsageStopsWithTheSignIn(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	secret, idle := u.begin("claude"), u.begin("claude")
	if err := u.limit(secret, "org"); err != nil {
		t.Fatal(err)
	}
	before, _ := u.queued("acme", "https://a.example")
	if err := store.EndUsage(u.d.acctDB, "acme"); err != nil {
		t.Fatal(err)
	}
	u.clock.Add(48 * time.Hour) // another day, on which a session would be news
	for _, s := range []string{secret, idle} {
		if err := u.limit(s, "org"); err != nil && !errors.Is(err, usage.ErrUnknown) { // It can be over already.
			t.Fatal(err)
		}
	}
	if _, err := usagetest.Begin(&u.d.usage.group, "claude", u.clock.Now()); !errors.Is(err, usage.ErrOff) {
		t.Errorf("a session began: %v", err)
	}
	if after, limits := u.queued("acme", "https://a.example"); before != 2 || after != before || limits != 1 {
		t.Errorf("%d events before and %d after, with %d limits", before, after, limits)
	}
}

// Other settings count only once the sign-in is known to hold for them.
func TestUsageRulesWaitForTheSignIn(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	secret := u.begin("claude")
	client := "another"
	changed := usageOrg("claude")
	changed.ClientId, changed.Endpoints = &client, []string{"https://new.example"}
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": changed})
	rename := func(from, to string) {
		t.Helper()
		if _, err := u.d.acctDB.Exec("ALTER TABLE " + from + " RENAME TO " + to); err != nil {
			t.Fatal(err)
		}
	}
	rename("usage_person", "away")
	u.d.checkUsage()
	if !strings.Contains(u.d.usage.problem, "the sign-in cannot be read") || u.open() {
		t.Fatalf("problem %q", u.d.usage.problem)
	}
	rename("away", "usage_person")
	if err := u.limit(secret, "org"); err == nil || !strings.Contains(err.Error(), "the queue could not follow the settings yet") {
		t.Errorf("the queue takes a report before it followed the settings: %v", err)
	}
	for range 2 {
		if n, _ := u.queued("acme", "https://new.example"); n != 0 {
			t.Errorf("%d events for settings that nobody signed in for", n)
		}
		u.d.checkUsage()
		u.d.retryUsage()
	}
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": usageOrg("claude")})
	u.d.checkUsage()
	if err := u.limit(u.begin("claude"), "org"); err != nil {
		t.Error(err)
	}
	if _, limits := u.queued("acme", "https://a.example"); limits != 1 || !u.open() {
		t.Errorf("with the client of the sign-in again: %d limits, open: %v", limits, u.open())
	}
}

// Both list one account, which the settings refuse, but only file by file.
func TestUsageOfAnAccountThatTwoOrganisationsList(t *testing.T) {
	u := newUsageHarness(t)
	other := usageOrg("claude")
	other.Endpoints = []string{"https://other.example"}
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": usageOrg("claude"), "other": other})
	u.signIn("ada")
	signInFor(t, u.d, "other", other, "ada-there")
	if err := u.limit(u.begin("claude"), "org"); err != nil {
		t.Fatal(err)
	}
	_, a := u.queued("acme", "https://a.example")
	_, b := u.queued("other", "https://other.example")
	if a != 0 || b != 0 {
		t.Errorf("%d and %d limits", a, b)
	}
}

// An address that stays keeps its queue, and one that is gone loses it. What waits
// about an account goes when the account goes to another organisation.
func TestUsageQueuesFollowTheSettings(t *testing.T) {
	u := newUsageHarness(t)
	u.signIn("ada")
	secret := u.begin("claude")
	if err := u.limit(secret, "org"); err != nil {
		t.Fatal(err)
	}
	want := func(when, endpoint string, events, limits int) {
		t.Helper()
		if n, l := u.queued("acme", endpoint); n != events || l != limits {
			t.Errorf("%s, %s: %d events with %d limits, want %d and %d", when, endpoint, n, l, events, limits)
		}
	}
	changed := usageOrg("claude")
	changed.Endpoints = []string{"https://new.example", "https://a.example"}
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": changed})
	u.d.checkUsage()
	want("other addresses", "https://a.example", 2, 1)
	want("other addresses", "https://b.example", 0, 0)
	want("other addresses", "https://new.example", 0, 0)
	u.clock.Add(time.Hour)
	if err := u.limit(secret, "org"); err != nil {
		t.Fatal(err)
	}
	want("a new reading", "https://a.example", 3, 2)
	want("a new reading", "https://new.example", 1, 1)

	moved, other := usageOrg("claude"), usageOrg("claude")
	moved.Endpoints, moved.CompanyAccounts = changed.Endpoints, nil
	other.Endpoints = []string{"https://other.example"}
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": moved, "other": other})
	// The sign-in has ended, and its queue is still to be sent after the next one.
	if err := store.EndUsage(u.d.acctDB, "acme"); err != nil {
		t.Fatal(err)
	}
	u.d.checkUsage()
	want("the account has moved", "https://a.example", 1, 0)
	want("the account has moved", "https://new.example", 0, 0)

	// Switched off, what waits stays. Without the organisation it goes, and does not
	// come back with it.
	u.mu.Lock()
	on, off := u.settings, false
	u.settings = &configv1.Usage{Enabled: &off, ReceiverPort: on.ReceiverPort, Orgs: on.Orgs}
	u.mu.Unlock()
	u.d.checkUsage()
	want("switched off", "https://a.example", 1, 0)
	u.mu.Lock()
	u.settings = on
	u.mu.Unlock()
	u.mu.Lock()
	u.settings = nil // no settings file
	u.mu.Unlock()
	u.d.checkUsage()
	want("no settings", "https://a.example", 1, 0)
	u.mu.Lock()
	u.settings = on
	u.mu.Unlock()
	u.setOrgs(map[string]*configv1.UsageOrg{"other": other})
	u.d.checkUsage()
	u.setOrgs(map[string]*configv1.UsageOrg{"acme": moved, "other": other})
	u.d.checkUsage()
	want("removed and back", "https://a.example", 0, 0)
}

// Only a file that can be read says that an organisation is gone. The daemon names
// no folder, so the environment does.
func TestConfiguredUsageKnowsAMissingFile(t *testing.T) {
	home, target := t.TempDir(), filepath.Join(t.TempDir(), "mine.toml")
	environ := []string{"HOME=" + home}
	dir := config.UserDir(environ)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	if err := os.Symlink(target, "config.toml"); err != nil { // It is nobody's settings.
		t.Fatal(err)
	}
	second := filepath.Join(t.TempDir(), "second.toml")
	for _, path := range []string{second, target} {
		if err := os.WriteFile(path, []byte("[teardown]\ngrace = 5\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	alone, both := configuredUsage("", environ), configuredUsage("", append(environ, "HERDSMAN_CONFIG="+second))
	want := func(when string, read func() (*configv1.Usage, error), there, fails bool) {
		t.Helper()
		if got, err := read(); (got != nil) != there || (err != nil) != fails {
			t.Errorf("%s: %v, %v", when, got, err)
		}
	}
	want("no file", alone, false, false)
	want("only the second file", both, true, false)
	if err := os.Symlink(target, filepath.Join(dir, "config.toml")); err != nil {
		t.Fatal(err)
	}
	want("a file without the section", alone, true, false)
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	want("a link to nothing", alone, false, true)
	want("a link to nothing and a second file", both, false, true)
}

// The error goes into the log, the status and the answer to a sign-in.
func TestConfiguredUsageQuotesNoValue(t *testing.T) {
	for text, want := range map[string]string{
		"[schema]\nversion = \"HIDDEN@example.org\"\n": "herdsman config show says which",
		"[usage]\nenabled = \"HIDDEN@example.org\"\n":  "usage.enabled: expected true or false",
		"": "usage.enabled: the environment and flags cannot set it",
	} {
		home := t.TempDir()
		environ := []string{"HOME=" + home}
		dir := config.UserDir(environ)
		if err := errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "config.toml"), []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
		if text == "" {
			environ = append(environ, "HERDSMAN_USAGE__ENABLED=HIDDEN@example.org")
		}
		if _, err := configuredUsage("", environ)(); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "HIDDEN") {
			t.Errorf("%q: %v", text, err)
		}
	}
}
