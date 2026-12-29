package watch

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/herdr"
	"github.com/arafathusayn/herdsman/internal/herdr/herdrtest"
)

func TestImplementersPollSetting(t *testing.T) {
	h := newHarness(t)
	h.screen("w9:p1", "working")
	h.screen("w9:p2", "working")
	if _, code := h.run(Implementers); code != 0 {
		t.Fatalf("default Implementers code = %d", code)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] != ImplementersPoll {
		t.Fatalf("default sleeps = %v; want [%v]", h.sleeps, ImplementersPoll)
	}
	h.sleeps = nil
	if _, code := h.run(Implementers, "HERDSMAN_IMPLEMENTERS_POLL", "2"); code != 0 {
		t.Fatalf("override Implementers code = %d", code)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] != 2*time.Second {
		t.Fatalf("override sleeps = %v; want [2s]", h.sleeps)
	}
	for _, bad := range []string{"0", "abc"} {
		srv := herdrtest.Start(t)
		herdrtest.Serve(srv)
		var out bytes.Buffer
		env := map[string]string{
			"HERDSMAN_REPORTS": t.TempDir(), "HERDSMAN_STATE": t.TempDir(),
			"HERDSMAN_IMPLEMENTERS": "im-a", "HERDSMAN_PANE_im_a": "w9:p1",
			"HERDSMAN_IMPLEMENTERS_POLL": bad,
		}
		lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
		d := Deps{Client: herdr.New(srv.Socket), Stdout: &out, Stderr: &out, Now: time.Now,
			Sleep: func(time.Duration) bool { return false }}
		if code := Implementers(context.Background(), lookup, d); code != 2 {
			t.Errorf("bad %q code = %d; want 2", bad, code)
		}
		if !strings.Contains(out.String(), "HERDSMAN_IMPLEMENTERS_POLL") {
			t.Errorf("bad %q stderr = %q; want variable name", bad, out.String())
		}
		if got := len(srv.Requests()); got != 0 {
			t.Errorf("bad %q made %d herdr requests; want 0", bad, got)
		}
	}
}

func TestReviewerPollSetting(t *testing.T) {
	h := newHarness(t)
	h.screen("w9:p3", "working")
	if _, code := h.run(Reviewer); code != 0 {
		t.Fatalf("default Reviewer code = %d", code)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] != ReviewerPoll {
		t.Fatalf("default sleeps = %v; want [%v]", h.sleeps, ReviewerPoll)
	}
	h.sleeps = nil
	if _, code := h.run(Reviewer, "HERDSMAN_REVIEWER_POLL", "2"); code != 0 {
		t.Fatalf("override Reviewer code = %d", code)
	}
	if len(h.sleeps) != 1 || h.sleeps[0] != 2*time.Second {
		t.Fatalf("override sleeps = %v; want [2s]", h.sleeps)
	}
	for _, bad := range []string{"0", "abc"} {
		srv := herdrtest.Start(t)
		herdrtest.Serve(srv)
		var out bytes.Buffer
		env := map[string]string{
			"HERDSMAN_REPORTS": t.TempDir(), "HERDSMAN_STATE": t.TempDir(),
			"HERDSMAN_REVIEWER_PANE": "w9:p3", "HERDSMAN_REVIEWER_POLL": bad,
		}
		lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
		d := Deps{Client: herdr.New(srv.Socket), Stdout: &out, Stderr: &out, Now: time.Now,
			Sleep: func(time.Duration) bool { return false }}
		if code := Reviewer(context.Background(), lookup, d); code != 2 {
			t.Errorf("bad %q code = %d; want 2", bad, code)
		}
		if !strings.Contains(out.String(), "HERDSMAN_REVIEWER_POLL") {
			t.Errorf("bad %q stderr = %q; want variable name", bad, out.String())
		}
		if got := len(srv.Requests()); got != 0 {
			t.Errorf("bad %q made %d herdr requests; want 0", bad, got)
		}
	}
}
