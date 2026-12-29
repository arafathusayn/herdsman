package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/daemon/store"
	"github.com/arafathusayn/herdsman/internal/ops"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
	"github.com/arafathusayn/herdsman/internal/usage"
	configv1 "github.com/arafathusayn/herdsman/sdk/config/v1"
	daemonv1 "github.com/arafathusayn/herdsman/sdk/daemon/v1"
)

// hang makes every read of the settings from now on wait until release.
func (h *authHarness) hang() (began chan struct{}, release func()) {
	h.t.Helper()
	end := make(chan struct{})
	began = make(chan struct{}, 99)
	h.reading.Store(new(func() { began <- struct{}{}; <-end }))
	release = sync.OnceFunc(func() { close(end) })
	h.t.Cleanup(release)
	return began, release
}

// within fails when it takes much longer than one wait for the settings.
func within(t *testing.T, what string, do func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); do() }()
	select {
	case <-done:
	case <-time.After(settingsWait + stopWait + 10*time.Second):
		t.Fatalf("%s waits for the settings file", what)
	}
}

func TestTheEndDoesNotWaitForTheSettings(t *testing.T) {
	s, p := newAuthHarness(t)
	sink := startReportSink(t, nil)
	s.reportsTo(sink.URL)
	s.mustLogIn(p, "acme")
	first := s.waits.next(t)
	s.report("acme", usage.Event{ID: "1"})
	d := s.d
	began, release := s.hang()
	first.over <- time.Time{}
	<-began
	within(t, "the end", s.inner.stop)
	// The read comes back to a daemon that is gone.
	release()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		d.usageSettings.mu.Lock()
		over := d.usageSettings.running == nil
		d.usageSettings.mu.Unlock()
		if over {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the read does not end")
		}
	}
	d.checkUsage()
	if d.usage.server != nil || len(d.usage.orgs) != 0 {
		t.Error("the port is open after the end")
	}
	want(t, "the address", sink.got())
	s.restart()
	s.waits.next(t)
	want(t, "after the start", sink.got(), "ada@example.org 1")
}

func TestNobodyWaitsForSettingsThatHang(t *testing.T) {
	s, p := newAuthHarness(t)
	s.mustLogIn(p, "acme")
	began, release := s.hang()
	checked := make(chan struct{})
	go func() { s.d.checkUsage(); close(checked) }()
	<-began
	locked := time.Now()
	s.d.usageReporting(core.Launch{}) // A launch asks this.
	if took := time.Since(locked); took > settingsWait/2 {
		t.Errorf("a launch waited %v", took)
	}
	within(t, "a check", func() { <-checked })
	for name, call := range map[string]func() error{
		"usage status": func() error {
			_, err := usageRPC{s.d}.Status(t.Context(), &daemonv1.UsageServiceStatusRequest{})
			return err
		},
		"auth status": func() error { _, err := s.Status(t.Context(), nil); return err },
		"a login":     func() error { _, err := s.logIn(p, "acme", ""); return err },
		"a heartbeat": func() error { s.d.tidySignIns(); s.d.checkUsage(); return errSettingsHang },
	} {
		within(t, name, func() {
			if call() == nil {
				t.Errorf("%s goes on without the settings", name)
			}
		})
	}
	if s.open() {
		t.Error("it reports under settings that nobody can read")
	}
	release()
	for deadline := time.Now().Add(20 * time.Second); !s.open(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("it does not go on after the file came back")
		}
		s.d.checkUsage()
	}
}

// Whoever asks while a read runs gets one that began after they asked, and all of
// them get the same.
func TestSettingsAreNeverOlderThanTheQuestion(t *testing.T) {
	var reads atomic.Int32
	began, goOn := make(chan int32, 9), make(chan struct{}, 9)
	d := &Daemon{cfg: Config{Usage: func() (*configv1.Usage, error) {
		n := reads.Add(1)
		began <- n
		<-goOn
		return &configv1.Usage{ReceiverPort: &n}, nil
	}}}
	got := make(chan int32, 9)
	ask := func() { got <- d.readUsage().settings.GetReceiverPort() }
	go ask()
	<-began
	for range 3 {
		go ask()
	}
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(time.Millisecond) {
		d.usageSettings.mu.Lock()
		joined := d.usageSettings.next != nil
		d.usageSettings.mu.Unlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("nobody waits for the next read")
		}
	}
	goOn <- struct{}{}
	goOn <- struct{}{}
	goOn <- struct{}{}
	goOn <- struct{}{}
	var all []int32
	for range 4 {
		all = append(all, <-got)
	}
	slices.Sort(all)
	if all[0] != 1 || all[1] < 2 {
		t.Errorf("reads %v", all)
	}
}

// An older read that comes late does not undo a newer one.
func TestAnOlderReadChangesNothing(t *testing.T) {
	s, p := newAuthHarness(t)
	s.mustLogIn(p, "acme")
	old := s.d.readUsage()
	off := false
	on := s.settings.Load()
	s.settings.Store(&configv1.Usage{Enabled: &off, Orgs: on.Orgs, ReceiverPort: on.ReceiverPort})
	s.d.checkUsage()
	s.d.followUsage(old)
	if s.open() {
		t.Error("the settings of before are back")
	}
	// The same when the newer read found what is applied already.
	off2 := s.settings.Load()
	s.settings.Store(on)
	old = s.d.readUsage()
	s.settings.Store(off2)
	s.d.followChanges()
	s.d.followUsage(old)
	if s.open() {
		t.Error("the settings of before are back after a read that changed nothing")
	}
	s.d.usage.mu.Lock()
	number := s.d.usage.read
	s.d.usage.mu.Unlock()
	s.d.followUsage(usageRead{number: number, err: errors.New("it came too late")})
	s.d.usage.mu.Lock()
	defer s.d.usage.mu.Unlock()
	if s.d.usage.problem != "" {
		t.Error(s.d.usage.problem)
	}
}

// The end waits for a sweep, and the sweep reads the same file.
func TestTheEndDoesNotWaitForASweepThatReadsTheSettings(t *testing.T) {
	h := newHarness(t)
	h.stop()
	began, end := make(chan struct{}, 9), make(chan struct{})
	t.Cleanup(sync.OnceFunc(func() { close(end) }))
	h.cfg.RetentionPolicy = func() (ops.Retention, error) {
		began <- struct{}{}
		<-end
		return ops.Retention{}, nil
	}
	h.start() // It sweeps at once.
	select {
	case <-began:
	case <-time.After(20 * time.Second):
		t.Fatal("no sweep")
	}
	at := time.Now()
	within(t, "the end", h.stop)
	if took := time.Since(at); took > settingsWait/2 {
		t.Errorf("the end took %v", took)
	}
}

// The same for a start that fails after something asked for them.
func TestAFailedStartLetsGoOfTheSettings(t *testing.T) {
	h := newHarness(t)
	h.stop()
	socket := SocketPath(h.ph)
	_ = os.Remove(socket)
	if err := os.MkdirAll(filepath.Join(socket, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	end := make(chan struct{})
	defer close(end)
	h.cfg.RetentionPolicy = func() (ops.Retention, error) { <-end; return ops.Retention{}, nil }
	d := New(h.cfg)
	if err := d.Start(); err == nil {
		t.Fatal("it started")
	}
	at := time.Now()
	if _, err := d.readRetention(); err == nil || time.Since(at) > settingsWait/2 {
		t.Errorf("%v after %v", err, time.Since(at))
	}
}

// A read that is older than the last can still come with news of the sign-ins.
func TestAnOlderReadStillLooksAtTheSignIns(t *testing.T) {
	s, p := newAuthHarness(t)
	s.d.checkUsage()
	s.mustLogIn(p, "acme")
	if err := s.d.ops.Read(func(c store.Conn) error { return store.EndUsage(c, "acme") }); err != nil {
		t.Fatal(err)
	}
	if !s.open() {
		t.Fatal("the port is not open")
	}
	old := s.d.readUsage()
	s.d.followChanges() // Somebody else finds the same settings meanwhile.
	s.d.followUsage(old)
	if s.open() {
		t.Error("the port is still open for a sign-in that ended")
	}
}
