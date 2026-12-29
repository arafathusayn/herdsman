package watchdog

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

var toBreach = rss(1, 1, 2000)

const exiting = "herdsman watchdog: web RSS=2000B budget=1000B sustained=15s (exiting with code 76)\n"

func TestExitAfterTheCommandEnded(t *testing.T) {
	r := newRig(t, Options{Mode: ModeExit}, &fakeSampler{values: append(slices.Clone(toBreach), toBreach[2], toBreach[2], sample{})})
	r.step(t, 5)
	within(t, r.stops, "the stop of the command")
	within(t, r.h.done, "the end of the watching")
	if !r.h.Ending() || len(r.exits) != 0 {
		t.Fatal("exit before the command has ended its work")
	}
	done := make(chan struct{})
	go func() { r.h.Finish(); r.h.Finish(); close(done) }()
	if code := within(t, r.exits, "the exit"); code != ExitWatchdog {
		t.Fatalf("exit %d", code)
	}
	within(t, done, "Finish, in a test whose exit returns")
	if got := ReadFlags(r.dir); !slices.Equal(got, []string{"watchdog web RSS 2000B>1000B"}) {
		t.Fatalf("the record of the exit = %q", got)
	}
	if got := r.out.String(); got != Notice+"\n"+exiting {
		t.Fatalf("stderr = %q", got)
	}
	if r.smp.calls != 5 || len(r.exits)+len(r.kills)+len(r.stops) != 0 {
		t.Fatalf("%d samples, more than one end", r.smp.calls)
	}
}

func TestCutOff(t *testing.T) {
	cut := "herdsman watchdog: web did not end within 10s and was cut off (exit code 76)\n"
	for name, o := range map[string]Options{
		"the command never ends": {},
		"the stop blocks":        {Stop: func() { select {} }},
		"the flag blocks":        {Flags: flagFunc(func([]string) error { select {} })},
		"the exit blocks":        {Exit: func(int) { select {} }},
	} {
		t.Run(name, func(t *testing.T) {
			o.Mode = ModeExit
			r := newRig(t, o, &fakeSampler{values: toBreach})
			r.step(t, 4)
			r.tick(t) // the flag may block this one for good
			if name == "the exit blocks" {
				go r.h.Finish()
			}
			deadline := time.Now().Add(testWait)
			for !r.h.Ending() {
				if time.Now().After(deadline) {
					t.Fatal("no decision")
				}
				time.Sleep(time.Millisecond)
			}
			r.clk.limit <- time.Time{}
			if code := within(t, r.kills, "the hard end"); code != ExitWatchdog {
				t.Fatalf("exit %d", code)
			}
			if !strings.Contains(r.out.String(), cut) || len(r.exits) != 0 {
				t.Fatalf("stderr = %q", r.out.String())
			}
		})
	}
}

type flagFunc func([]string) error

func (f flagFunc) Write(lines []string) error { return f(lines) }

func TestCutOffDoesNotWaitForStderr(t *testing.T) {
	r := newRig(t, Options{Mode: ModeExit, Stderr: newBlocked(t)}, &fakeSampler{values: toBreach})
	r.step(t, 5)
	r.clk.limit <- time.Time{}
	if code := within(t, r.kills, "the hard end"); code != ExitWatchdog {
		t.Fatalf("exit %d", code)
	}
}

func TestExitWithBlockedStderr(t *testing.T) {
	r := newRig(t, Options{Mode: ModeExit, Stderr: newBlocked(t)}, &fakeSampler{values: toBreach})
	r.step(t, 5)
	go r.h.Finish()
	if code := within(t, r.exits, "the exit"); code != ExitWatchdog {
		t.Fatalf("exit %d", code)
	}
}

func TestNoDecisionAfterSettle(t *testing.T) {
	r := newRig(t, Options{Mode: ModeExit}, &fakeSampler{values: toBreach})
	r.step(t, 4)
	r.h.Settle()
	if r.h.exiter.decide() || r.h.Ending() {
		t.Fatal("a decision after the command ended")
	}
	r.h.Finish()
	if len(r.exits)+len(r.stops) != 0 {
		t.Fatal("the watchdog ended a command that had ended")
	}
	if _, err := os.Lstat(r.flag()); !os.IsNotExist(err) {
		t.Fatalf("flag: %v", err)
	}
}

func TestOneDecision(t *testing.T) {
	r := newRig(t, Options{Mode: ModeExit}, &fakeSampler{values: toBreach})
	r.step(t, 5)
	if r.h.exiter.decide() {
		t.Fatal("a second decision")
	}
	within(t, r.stops, "the stop")
	go r.h.Finish()
	within(t, r.exits, "the exit")
	if len(r.stops) != 0 {
		t.Fatal("stopped twice")
	}
}
