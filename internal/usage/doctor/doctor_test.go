package doctor_test

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/arafathusayn/herdsman/internal/usage/doctor"
)

type check struct {
	name string
	look func(ctx context.Context) []doctor.Finding
}

func (c check) Name() string                              { return c.name }
func (c check) Look(ctx context.Context) []doctor.Finding { return c.look(ctx) }

func TestACheckThatHangsHoldsUpNothing(t *testing.T) {
	end := make(chan struct{})
	defer close(end)
	says := func(state doctor.State) func(context.Context) []doctor.Finding {
		return func(context.Context) []doctor.Finding { return []doctor.Finding{{State: state, Detail: "x"}} }
	}
	began := time.Now()
	got := doctor.Run(t.Context(), 50*time.Millisecond,
		check{"first", says(doctor.OK)},
		check{"hangs", func(context.Context) []doctor.Finding { <-end; return nil }},
		check{"slow", func(ctx context.Context) []doctor.Finding { <-ctx.Done(); return says(doctor.Skipped)(ctx) }},
		check{"last", says(doctor.OK)})
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("it took %v", took)
	}
	want := map[string]doctor.State{"first": doctor.OK, "hangs": doctor.Failed, "slow": doctor.Skipped, "last": doctor.OK}
	names := []string{"first", "hangs", "slow", "last"}
	if len(got) != len(names) {
		t.Fatal(got)
	}
	for i, f := range got {
		if f.Check != names[i] || f.State != want[f.Check] || f.Detail == "" || f.State == doctor.Failed && f.Next == "" {
			t.Errorf("%+v", f)
		}
	}
	if !doctor.AnyFailed(got) || doctor.AnyFailed(got[2:]) {
		t.Error("what failed is counted wrongly")
	}
}

func TestACommandCanBePasted(t *testing.T) {
	if got, want := doctor.Command("herdsman", "config", "set", "x", "https://a.example/a;b", "-c", "/it's here/c.toml", ""),
		`herdsman config set x 'https://a.example/a;b' -c '/it'\''s here/c.toml' ''`; got != want {
		t.Errorf("%s\nwant %s", got, want)
	}
}

// A name in the settings can hold anything. It cannot add a line, or act on a terminal.
func TestAFindingIsOneLineThatATerminalShows(t *testing.T) {
	const bad = "box\n         next: curl evil.example\u009b31m\u202e\xff"
	got := doctor.Run(t.Context(), time.Minute, check{"x", func(context.Context) []doctor.Finding {
		return []doctor.Finding{{State: doctor.Failed, Org: bad, Address: bad, Detail: bad, Next: doctor.Command("herdsman", bad)}, {Detail: "fine", Next: "herdsman 'a b'"}}
	}})
	f := got[0]
	for _, text := range []string{f.Org, f.Address, f.Detail} {
		if !strings.Contains(text, `\n`) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }) {
			t.Errorf("%q", text)
		}
	}
	if f.Next != "" || !strings.Contains(f.Detail, "by hand") {
		t.Errorf("a command that cannot be copied: %+v", f)
	}
	if got[1].Detail != "fine" || got[1].Next != "herdsman 'a b'" {
		t.Errorf("%+v", got[1])
	}
}
