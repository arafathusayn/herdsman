package core_test

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/launch"
	"github.com/arafathusayn/herdsman/internal/runtime/core"
)

// startReporting registers a launch whose registrar offers reporting.
func startReporting(t *testing.T, l func(*world) core.Launch, report func(launch.Reporting, string, []string, []string) ([]string, []string, error)) (argv, env []string, stderr string, asked int64) {
	t.Helper()
	w := newWorld(t)
	var count atomic.Int64
	w.reg.Reporting = func(core.Launch) (*launch.Reporting, func()) {
		count.Add(1)
		return &launch.Reporting{Service: "claude", URL: "http://127.0.0.1:1", Secret: "5ec2e7"}, func() {}
	}
	x := l(w)
	rec := w.spawn(x)
	w.peer.Store(int64(w.pidOf(rec.TerminalAddress)))
	done := make(chan error, 1)
	go func() {
		_, err := w.p.RegisterStep(testCtx(t), x, core.Timeouts{Register: 10 * time.Second, Poll: 20 * time.Millisecond})
		done <- err
	}()
	var errs strings.Builder
	wr := &launch.Wrapper{Socket: w.reg.Path, Intent: x.Intent, Environ: []string{}, Stderr: &errs, DialWait: 2 * time.Second, Report: report,
		Exec: func(_ string, a, e []string) error { argv, env = slices.Clone(a), slices.Clone(e); return nil }}
	if code := wr.Main(testCtx(t)); code != 0 {
		t.Fatalf("wrapper %d: %s", code, errs.String())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return argv, env, errs.String(), count.Load()
}

func TestReportingComesWithTheRegistration(t *testing.T) {
	one := func(w *world) core.Launch { return w.launchOf("eps", "eps-o", "orchestrator", "claude") }
	argv, env, _, asked := startReporting(t, one, func(to launch.Reporting, _ string, args, env []string) ([]string, []string, error) {
		return append([]string{"--more"}, args...), append(env, "SECRET="+to.Secret), nil
	})
	if asked != 1 || !slices.Equal(argv, []string{"/usr/local/bin/claude", "--more"}) || !slices.Contains(env, "SECRET=5ec2e7") {
		t.Errorf("%d, %q, %q", asked, argv, env)
	}
	// One that cannot report starts as it was, and says why without the secret.
	argv, env, stderr, _ := startReporting(t, one, func(launch.Reporting, string, []string, []string) ([]string, []string, error) {
		return nil, nil, errors.New("not here")
	})
	if !slices.Equal(argv, []string{"/usr/local/bin/claude"}) || strings.Contains(strings.Join(env, " "), "5ec2e7") || !strings.Contains(stderr, "not here") || strings.Contains(stderr, "5ec2e7") {
		t.Errorf("%q, %q, %q", argv, env, stderr)
	}
}
