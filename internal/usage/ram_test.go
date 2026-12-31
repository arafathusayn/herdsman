package usage_test

import (
	"fmt"
	"testing"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// The reports that were written longest ago go first, and the memory remembers that.
func TestTooManyReportsWithoutAFile(t *testing.T) {
	m := usage.InRAM()
	save := func(id int) {
		t.Helper()
		e := usage.Event{ID: fmt.Sprint(id), To: []string{"https://a.example"}}
		if err := m.Save([]usage.Record{{Handover: usage.Handover{Events: []usage.Event{e}}}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for id := range 1000 {
		save(id)
	}
	save(0) // It is written again.
	if since, err := m.Lost(); err != nil || !since.IsZero() {
		t.Errorf("lost since %v, %v", since, err)
	}
	save(1000)
	waiting, _, err := m.Pending(0, 2000)
	if err != nil || len(waiting) != 1000 {
		t.Fatalf("%d wait, %v", len(waiting), err)
	}
	if first, again := waiting[0].Events[0].ID, waiting[998].Events[0].ID; first != "2" || again != "0" {
		t.Errorf("%s is the first and %s the last but one", first, again)
	}
	if since, err := m.Lost(); err != nil || since.IsZero() {
		t.Errorf("nothing is lost, %v", err)
	}
}

// A newer report can come between the handover of an older one and its clear.
func TestAClearLeavesANewerReport(t *testing.T) {
	m := usage.InRAM()
	version := func(name string) usage.Handover {
		return usage.Handover{Events: []usage.Event{{ID: "one", Name: name, To: []string{"https://a.example"}}}}
	}
	for _, name := range []string{"old", "new"} {
		if err := m.Save([]usage.Record{{Handover: version(name)}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		clear string
		left  int
	}{{"old", 1}, {"new", 0}} {
		if err := m.Clear(version(c.clear)); err != nil {
			t.Fatal(err)
		}
		if waiting, _, err := m.Pending(0, 10); err != nil || len(waiting) != c.left {
			t.Errorf("%d wait after the clear of the %s one, %v", len(waiting), c.clear, err)
		}
	}
}
