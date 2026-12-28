package privatefile

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
)

// held is a descriptor with a whole line in it, whose writer stays open.
func held(t *testing.T) int {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close(); r.Close() })
	if _, err := w.WriteString("a whole line\n"); err != nil {
		t.Fatal(err)
	}
	fd, err := syscall.Dup(int(r.Fd()))
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

func ends(t *testing.T, read func() ([]byte, error)) {
	t.Helper()
	done := make(chan error, 1)
	go func() { _, err := read(); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrNoEnd) {
			t.Error(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an open writer holds the read")
	}
}

func TestAWriterThatStaysOpenHoldsNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	stopped, late := held(t), held(t)
	ends(t, func() ([]byte, error) { return ReadDescriptor(ctx, stopped, 100) })
	ends(t, func() ([]byte, error) { return readDescriptor(context.Background(), late, 100, 20*time.Millisecond) })
}
