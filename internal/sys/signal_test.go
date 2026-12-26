package sys

import (
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"
)

func TestAnIgnoredSignalStaysIgnored(t *testing.T) {
	signal.Ignore(syscall.SIGHUP) // for good: nothing takes this back
	got := make(chan os.Signal, 2)
	Notify(got, syscall.SIGHUP) // alone, it must not mean every signal
	Notify(got, syscall.SIGHUP, syscall.SIGUSR1)
	defer signal.Stop(got)
	none, stopNone := NotifyContext(syscall.SIGHUP)
	defer stopNone()
	both, stopBoth := NotifyContext(syscall.SIGHUP, syscall.SIGUSR1)
	defer stopBoth()
	if !signal.Ignored(syscall.SIGHUP) {
		t.Fatal("the ignored signal was switched on")
	}
	for _, s := range []syscall.Signal{syscall.SIGHUP, syscall.SIGUSR1} {
		if err := syscall.Kill(os.Getpid(), s); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case s := <-got:
		if s != syscall.SIGUSR1 {
			t.Errorf("got %v", s)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no signal came")
	}
	select {
	case <-both.Done():
	case <-time.After(5 * time.Second):
		t.Error("the context goes on after a signal that is not ignored")
	}
	if none.Err() != nil {
		t.Error("the context ended without a signal of its own")
	}
	stopNone()
	if none.Err() == nil {
		t.Error("cancel does not end the context")
	}
}
