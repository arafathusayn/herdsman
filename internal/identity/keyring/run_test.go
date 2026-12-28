package keyring

import (
	"context"
	"errors"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/identity"
)

// script is a store whose tool is a shell script.
func script(system, text string, drain time.Duration) Store {
	return Store{OS: system, Service: "herdsman/usage", Run: func(ctx context.Context, stdin, _ string, _ ...string) (string, string, int, error) {
		return runWithin(drain)(ctx, stdin, "sh", "-c", text)
	}}
}

// A child that the tool leaves behind can hold its output open for as long as it runs,
// and can still write the rest of it. The exit code says nothing about that.
func TestAToolThatLeavesAChildHoldsNobodyUp(t *testing.T) {
	open := func() int {
		files, err := os.ReadDir("/dev/fd")
		if err != nil {
			t.Fatal(err)
		}
		return len(files)
	}
	if out, _, code, err := runWithin(time.Minute)(t.Context(), "", "sh", "-c", "echo item"); out != "item\n" || code != 0 || err != nil {
		t.Fatalf("%q, %d, %v", out, code, err)
	}
	files, routines := open(), runtime.NumGoroutine()
	began := time.Now()
	for text, want := range map[string]int{"sleep 60 & echo item": 0, "sleep 60 & exit 1": 1, "sleep 60 >/dev/null & exit 44": 44, "sleep 60 2>/dev/null & exit 1": 1} {
		if _, _, code, err := runWithin(50*time.Millisecond)(t.Context(), "", "sh", "-c", text); !errors.Is(err, errCut) || code != want {
			t.Errorf("%s: %d, %v", text, code, err)
		}
	}
	// The end of the caller ends the wait for the child too.
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, _, _, err := runWithin(time.Minute)(ctx, "", "sh", "-c", "sleep 60 & echo item"); err == nil {
		t.Error("the caller is gone, and the answer is whole")
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Errorf("it took %v", took)
	}
	if now := open(); now > files {
		t.Errorf("%d files are open, and %d were", now, files)
	}
	for end := time.Now().Add(10 * time.Second); runtime.NumGoroutine() > routines; runtime.Gosched() {
		if time.Now().After(end) {
			t.Fatalf("%d goroutines run, and %d did", runtime.NumGoroutine(), routines)
		}
	}
}

// secret-tool says only on standard error that it did not look at all. When that is cut
// off, nobody knows whether the item is missing.
func TestAnAnswerThatIsCutOffIsNoAnswer(t *testing.T) {
	for name, c := range map[string]struct{ os, text string }{
		"half an item":            {"darwin", "printf YWJj; sleep 60 & exit 0"},
		"half an item, Linux":     {"linux", "printf YWJj; sleep 60 & exit 0"},
		"a reason that is late":   {"linux", "(sleep 60; echo unavailable >&2) & exit 1"},
		"a code that says enough": {"darwin", "sleep 60 & exit 44"},
	} {
		s := script(c.os, c.text, 50*time.Millisecond)
		if got, err := s.Load(t.Context(), "sign-in"); !errors.Is(err, errCut) || got != nil {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		if err := s.Probe(t.Context()); err == nil {
			t.Errorf("%s: the keychain counts as open", name)
		}
	}
	began := time.Now()
	if _, err := script("linux", "exit 1", time.Minute).Load(t.Context(), "sign-in"); !errors.Is(err, identity.ErrNoSecret) || time.Since(began) > 30*time.Second {
		t.Errorf("a plain miss: %v after %v", err, time.Since(began))
	}
}

// cutter keeps one item. Its writes are always cut off, and so are the first reads.
type cutter struct {
	item     string
	lost     bool // it says that it wrote, and did not
	cutReads int
	reads    int
}

func (c *cutter) run(_ context.Context, stdin, _ string, args ...string) (string, string, int, error) {
	switch args[0] {
	case "lookup":
		c.reads++
		if c.reads <= c.cutReads {
			return c.item, "", 0, errCut
		}
		return c.item, "", 0, nil
	case "store":
		if !c.lost {
			c.item = stdin
		}
	case "clear":
		c.item = ""
	}
	return "", "", 0, errCut
}

func TestAWriteThatIsCutOffIsDone(t *testing.T) {
	c := &cutter{}
	s := Store{OS: "linux", Service: "herdsman/usage", Run: c.run}
	if err := s.Save(t.Context(), "sign-in", []byte("new")); err != nil || c.item != "bmV3" {
		t.Errorf("%q, %v", c.item, err)
	}
	if err := s.Delete(t.Context(), "sign-in"); err != nil || c.item != "" {
		t.Errorf("%q, %v", c.item, err)
	}
}

func TestASaveNeedsAWholeAnswerWithTheItem(t *testing.T) {
	for name, c := range map[string]struct {
		tool  cutter
		good  bool
		reads int
	}{
		"cut off once":             {cutter{cutReads: 1}, true, 2},
		"cut off twice":            {cutter{cutReads: 2}, false, 2},
		"the item of before":       {cutter{item: "b2xk", lost: true}, false, 1},
		"the same, after a cut":    {cutter{item: "b2xk", lost: true, cutReads: 1}, false, 2},
		"the same, never complete": {cutter{item: "b2xk", lost: true, cutReads: 9}, false, 2},
	} {
		s := Store{OS: "linux", Service: "herdsman/usage", Run: c.tool.run}
		if err := s.Save(t.Context(), "sign-in", []byte("new")); (err == nil) != c.good || c.tool.reads != c.reads {
			t.Errorf("%s: %v after %d reads", name, err, c.tool.reads)
		}
	}
}
