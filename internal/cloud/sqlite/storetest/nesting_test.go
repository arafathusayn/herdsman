package storetest

import "testing"

func TestOnlyAWriteInsideAReadMayNest(t *testing.T) {
	real, failed := fail, 0
	fail = func(string) { failed++ }
	defer func() { fail = real }()
	one, two := new(int), new(int)
	type call struct {
		store  any
		writes bool
	}
	read, write := call{one, false}, call{one, true}
	for name, c := range map[string]struct {
		calls   []call
		refused bool
	}{
		"a write in a read":              {[]call{read, write}, false},
		"a read in a read":               {[]call{read, read}, true},
		"a read in a write":              {[]call{write, read}, true},
		"a write in a write":             {[]call{write, write}, true},
		"a write in a write in a read":   {[]call{read, write, write}, true},
		"a read of another store inside": {[]call{write, {two, false}}, false},
	} {
		run := func() (refused bool) {
			failed = 0
			for _, c := range c.calls {
				defer NoNesting(c.store, c.writes)()
			}
			return failed > 0
		}
		if got := run(); got != c.refused {
			t.Errorf("%s: refused %v", name, got)
		}
		t.Run(name, func(t *testing.T) {
			AllowNesting(t)
			if run() {
				t.Error("refused although it is allowed")
			}
		})
	}
	// One behind the other, and beside each other, is not nesting.
	failed = 0
	NoNesting(one, true)()
	ended := NoNesting(one, true)
	done := make(chan struct{})
	go func() { defer close(done); NoNesting(one, false)() }()
	<-done
	ended()
	if failed > 0 || len(open) > 0 {
		t.Errorf("%d refused, still open: %v", failed, open)
	}
}
