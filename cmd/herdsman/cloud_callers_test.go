package main

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/adapter/googleid"
	"github.com/arafathusayn/herdsman/internal/cloud/adapter/systemclock"
	"github.com/arafathusayn/herdsman/internal/cloud/installation"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/server"
	"github.com/arafathusayn/herdsman/internal/sys"
)

// stillClock stands still until a test moves it.
type stillClock struct {
	systemclock.Clock
	passed *time.Duration
}

func (c stillClock) Now() time.Time {
	return time.Date(2030, 1, 2, 3, 0, 0, 0, time.UTC).Add(*c.passed)
}
func (c stillClock) Elapsed() time.Duration { return *c.passed }

// The whole server without a network, so that the time and the addresses are those of the test.
func TestTheLimitOfEachCallerBehindAProxy(t *testing.T) {
	passed := time.Duration(0)
	clock := stillClock{passed: &passed}
	folder := installation.Folder(filepath.Join(t.TempDir(), "cloud"))
	path, _ := receiptKey(t)
	key := installation.Key{File: path}
	settings := installation.Settings{Address: "https://cloud.example.org", ClientID: "1-a.apps.googleusercontent.com", Domain: "example.org", FirstAdmin: "ada@example.org"}
	if _, err := folder.Make(t.Context(), settings, key, cloudStore(clock)); err != nil {
		t.Fatal(err)
	}
	now := people.StartTime(clock)
	settings, store, err := folder.Open(t.Context(), key, cloudStore(now))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	quiet := slog.New(slog.DiscardHandler)
	work, err := startUsage(t.Context(), store, now, clock.Elapsed(), sys.BootName, quiet)
	if err != nil {
		t.Fatal(err)
	}
	keys := googleid.NewKeys(nil, now.Now)
	browsers, err := cloudBrowsers(folder, settings, webClientFile(t, webClientID, settings.Address), keys, now)
	if err != nil {
		t.Fatal(err)
	}
	// begin gives a new server, and what it writes to the log.
	begin := func(ai cloudTools) (send func(real ...string) int, log *bytes.Buffer) {
		t.Helper()
		log = new(bytes.Buffer)
		g, _, err := cloudGuard(t.Context(), settings, store, now, keys, installation.TerminalClient{}, browsers, ai, work, server.NewHealth(nil, quiet), slog.New(slog.NewJSONHandler(log, nil)))
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		// Each request comes over another machine of the proxy, and to the other one of the two addresses.
		return func(real ...string) int {
			n++
			r := httptest.NewRequest("GET", settings.Address+"/oauth/authorize", nil)
			if n%2 == 0 {
				r = httptest.NewRequest("POST", settings.Address+"/oauth/token", strings.NewReader("grant_type=none"))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			machine := fmt.Sprintf("10.%d.%d.7", n/250, n%250)
			r.RemoteAddr = machine + ":5000"
			r.Header.Set("X-Forwarded-For", "203.0.113.9, "+machine)
			for _, value := range real {
				r.Header.Add("X-Real-IP", value)
			}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, r)
			return w.Code
		}, log
	}
	// passes says how many of these requests are not held back.
	passes := func(send func(...string) int, times int, real ...string) (n int) {
		t.Helper()
		for i := range times {
			switch code := send(real...); code {
			case http.StatusBadRequest:
				if n++; n != i+1 {
					t.Error("one passes behind one that was held back")
				}
			case http.StatusTooManyRequests:
			default:
				t.Fatal(code)
			}
		}
		return n
	}
	warnings := func(log *bytes.Buffer) (all []string) {
		for line := range strings.Lines(log.String()) {
			if strings.Contains(line, `"level":"WARN"`) {
				all = append(all, line)
			}
		}
		return all
	}

	// Without the option it is as it was: the last address counts, and here it is never the same.
	send, log := begin(cloudTools{on: true, behindProxy: true})
	if n := passes(send, 300, "198.51.100.7"); n != 300 {
		t.Errorf("without the option %d of 300 pass", n)
	}
	if all := warnings(log); len(all) != 0 {
		t.Errorf("without the option the log says %q", all)
	}

	named := cloudTools{on: true, behindProxy: true, callerHeader: "x-real-ip"}
	send, log = begin(named)
	if n := passes(send, 101, "198.51.100.7"); n != 100 {
		t.Errorf("%d of 101 pass", n)
	}
	if n := passes(send, 101, "198.51.100.8"); n != 100 {
		t.Errorf("%d of 101 pass from somebody else", n)
	}
	if all := warnings(log); len(all) != 0 {
		t.Errorf("with a good header the log says %q", all)
	}
	// Whoever has no name shares one limit with each other, and with nobody who has one.
	pass := 0
	for i, values := range slices.Repeat([][]string{nil, {""}, {"198.51.100.7", "198.51.100.8"}, {"198.51.100.9, 198.51.100.10"}, {"hunter2"}}, 21) {
		if send(values...) == http.StatusBadRequest {
			pass++
		} else if i < 100 {
			t.Fatal("request", i, "is held back")
		}
	}
	if pass != 100 {
		t.Errorf("%d of 105 without a name pass", pass)
	}
	if n := passes(send, 1, "198.51.100.11"); n != 1 {
		t.Error("they hold up somebody who has one")
	}
	passed += time.Hour - time.Second
	send()
	if all := warnings(log); len(all) != 1 || !strings.Contains(all[0], `"requests":1}`) {
		t.Errorf("within an hour the log says %q", all)
	}
	passed += time.Second
	send("hunter2")
	send()
	all := warnings(log)
	if len(all) != 2 || !strings.Contains(all[1], `"requests":106}`) {
		t.Errorf("after an hour the log says %q", all)
	}
	for _, not := range []string{"hunter2", "198.51", "203.0", "10.0", "10.1"} {
		if strings.Contains(strings.Join(all, ""), not) {
			t.Errorf("the log has %q", not)
		}
	}
}

// So many callers that the new ones share one limit. Those without a name keep theirs.
func TestNobodyWithoutANameSharesWithVeryManyCallers(t *testing.T) {
	calls, caller := cloudTools{on: true, behindProxy: true, callerHeader: "X-Real-IP"}.callers(func() time.Time { return time.Unix(1000, 0) }, slog.New(slog.DiscardHandler))
	take := func(value string) bool {
		return calls.Take(caller(&http.Request{Header: http.Header{"X-Real-Ip": {value}}}))
	}
	for i := range 20_000 {
		take(fmt.Sprintf("10.0.%d.%d", i/250, i%250))
	}
	if take("198.51.100.7") {
		t.Fatal("a new caller has a limit of their own, so this shows nothing")
	}
	for i := range 101 {
		if got := take("unknown"); got != (i < 100) {
			t.Fatal("without a name, request", i, got)
		}
	}
}

func TestTheLimitOfEachCallerAtTheRealProgram(t *testing.T) {
	g := newPretendGoogle(t)
	program := g.program()
	t.Setenv("HERDSMAN_CLOUD_TEST", g.folder)
	t.Setenv("HOME", t.TempDir())
	key, _ := receiptKey(t)
	folder, listen := filepath.Join(t.TempDir(), "cloud"), freePort(t)
	address := "http://" + listen
	where := cloudOptions(folder, key)
	if out, err := exec.Command(program, append(append(append([]string{"cloud", "init"}, where...), cloudSettings...), "--url", address)...).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	tool, web := &aiTool{t: t}, webClientFile(t, webClientID, address)
	n := 0
	send := func(caller string) int {
		t.Helper()
		n++
		status, _, _ := tool.do("GET", address+"/oauth/authorize", "", "", "X-Forwarded-For", fmt.Sprintf("192.0.2.%d", n%250), "X-Real-IP", caller)
		return status
	}
	// held sends until one is held back. The time goes on here, and each second gives five more.
	held := func(what string, caller func(int) string) {
		t.Helper()
		begin := time.Now()
		for i := 1; ; i++ {
			status := send(caller(i))
			if status == http.StatusTooManyRequests && i > 100 {
				return
			}
			if most := 101 + 5*int(time.Since(begin)/time.Second+1); status != http.StatusBadRequest || i > most {
				t.Fatalf("%s: request %d gets %d", what, i, status)
			}
		}
	}
	serve := func(header string, during func()) string {
		t.Helper()
		run := startCloud(t, program, append(where, "--listen", listen, "--web-client-file", web, "--mcp", "--behind-proxy", "--caller-header", header)...)
		during()
		if err := run.Process.Signal(syscall.SIGTERM); err != nil {
			t.Fatal(err)
		}
		if err := run.Wait(); err != nil {
			t.Errorf("%v\n%s", err, run.log)
		}
		return run.log.String()
	}
	log := serve("X-Real-IP", func() {
		held("one caller", func(int) string { return "198.51.100.7" })
		if status := send("198.51.100.8"); status != http.StatusBadRequest {
			t.Errorf("a second caller gets %d", status)
		}
	})
	if strings.Contains(log, "WARN") {
		t.Errorf("the log complains:\n%s", log)
	}
	wrong := serve("X-Real-Address", func() {
		held("a header that is not there", func(i int) string { return fmt.Sprintf("198.51.100.%d", i%250) })
	})
	if strings.Count(wrong, "WARN") != 1 || !strings.Contains(wrong, "--caller-header did not hold one address") || strings.Contains(log+wrong, "198.51.") || strings.Contains(log+wrong, "192.0.2.") {
		t.Errorf("the log says:\n%s", wrong)
	}
}
