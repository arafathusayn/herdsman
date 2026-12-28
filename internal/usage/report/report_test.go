package report

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

type kept struct {
	events []Event
	err    error
}

func (k kept) Each(take func(Event)) (Skipped, error) {
	for _, e := range k.events {
		take(e)
	}
	return Skipped{Lines: 1}, k.err
}

type staff []string

func (s staff) Emails() ([]string, error) {
	if s == nil {
		return nil, errors.New("no list")
	}
	return s, nil
}

var (
	week52 = Week{2026, 52}
	usual  = Bounds{Near: 80, Low: 10}
)

func at(text string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", text)
	if err != nil {
		panic(err)
	}
	return t
}

func reported(t *testing.T, events ...Event) Report {
	t.Helper()
	r, err := Make(kept{events: events}, staff{"ada@example.org"}, week52, usual)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func limit(email string, seen, reset string, used float64) Event {
	l := Limit{Service: "claude", Company: true, Name: "seven_day", Window: weekly, Used: &used, Applies: true}
	if reset != "" {
		l.ResetsAt = at(reset)
	}
	return Event{ID: email + seen, Email: email, Time: at(seen), Fact: l}
}

func shown(list []Reading) string {
	var out []string
	for _, r := range list {
		used := "-"
		if r.Used != nil {
			used = fmt.Sprint(*r.Used)
		}
		out = append(out, strings.TrimSuffix(r.Email, "@example.org")+" "+r.Name+" "+used)
	}
	return strings.Join(out, ", ")
}

func TestAWeek(t *testing.T) {
	for text, start := range map[string]string{
		"2026-W52": "2026-12-21 00:00", "2026-W53": "2026-12-28 00:00", "2027-W01": "2027-01-04 00:00",
		"2025-W01": "2024-12-30 00:00", "2020-W53": "2020-12-28 00:00", "2021-W01": "2021-01-04 00:00",
	} {
		w, err := ParseWeek(text)
		if err != nil || !w.Start().Equal(at(start)) || w.End().Sub(w.Start()) != weekly || w.String() != text {
			t.Errorf("%s: %v, %v", text, w.Start(), err)
		}
	}
	for _, bad := range []string{"", "2026-52", "2026-W5", "2026-w52", "2026-W00", "2025-W53", "2026-W54", "2026-W99", " 2026-W52", "2026-W52\n", "-026-W01"} {
		if _, err := ParseWeek(bad); err == nil {
			t.Errorf("%q was taken", bad)
		}
	}
}

func TestOnlyTheWeekCounts(t *testing.T) {
	seen := func(when time.Time) bool {
		return len(reported(t, Event{ID: "1", Email: "ada@example.org", Time: when, Fact: Active{}}).Seen) == 1
	}
	first, after := at("2026-12-21 00:00"), at("2026-12-28 00:00")
	if seen(first.Add(-1)) || !seen(first) || !seen(after.Add(-1)) || seen(after) {
		t.Error("the bounds of the week are wrong")
	}
	if east := time.FixedZone("", 2*3600); seen(time.Date(2026, 12, 21, 1, 0, 0, 0, east)) {
		t.Error("the week is not in UTC")
	}
}

func TestWhoIsSeen(t *testing.T) {
	active := func(email, when string) Event { return Event{ID: when, Email: email, Time: at(when), Fact: Active{}} }
	r, err := Make(kept{events: []Event{
		active("ADA@Example.org ", "2026-12-21 00:00"), active("ada@example.org", "2026-12-21 05:00"), active("ada@example.org", "2026-12-23 05:00"),
		active("eve@example.org", "2026-12-21 00:00"), active("", "2026-12-21 00:00"), active(" ", "2026-12-21 00:00"), active("", "2026-12-01 00:00"),
	}}, staff{"Ada@example.org", "ada@EXAMPLE.org", "Bo@example.org"}, week52, usual)
	if err != nil {
		t.Fatal(err)
	}
	if want := []Person{{"ada@example.org", 2, true}, {"eve@example.org", 1, false}}; !slices.Equal(r.Seen, want) {
		t.Errorf("seen %v", r.Seen)
	}
	if !slices.Equal(r.NotSeen, []string{"bo@example.org"}) || r.Staff != 2 || r.Unverified != 2 || r.Skipped.Lines != 1 {
		t.Errorf("%+v", r)
	}
}

func TestCloseToALimit(t *testing.T) {
	five := limit("eve@example.org", "2026-12-22 10:00", "2026-12-22 12:00", 99)
	l := five.Fact.(Limit)
	l.Window, l.Name = 5*time.Hour, "five_hour"
	five.Fact = l
	private := limit("ada@example.org", "2026-12-22 10:00", "2026-12-22 12:00", 100)
	p := private.Fact.(Limit)
	p.Company = false
	private.Fact = p
	r := reported(t, five, private,
		limit("bo@example.org", "2026-12-22 10:00", "2026-12-25 00:00", 80), limit("bo@example.org", "2026-12-22 11:00", "2026-12-25 00:00", 7),
		limit("bo@example.org", "2026-12-26 10:00", "2026-12-30 00:00", 79.99), limit("cy@example.org", "2026-12-26 10:00", "", 81))
	if got := shown(r.Close); got != "bo seven_day 80, cy seven_day 81, eve five_hour 99" {
		t.Error(got)
	}
	if len(r.Barely) != 0 {
		t.Errorf("%v", shown(r.Barely))
	}
}

func TestBarelyUsed(t *testing.T) {
	const reset = "2026-12-24 12:00"
	none := limit("ada@example.org", "2026-12-24 11:00", reset, 0)
	l := none.Fact.(Limit)
	l.Used = nil
	none.Fact = l
	off := none
	l.Applies = false
	off.Fact = l
	for name, c := range map[string]struct {
		events          []Event
		barely, unclear string
	}{
		"a day before":                 {[]Event{limit("ada@example.org", "2026-12-23 12:00", reset, 9.99)}, "ada seven_day 9.99", ""},
		"longer before":                {[]Event{limit("ada@example.org", "2026-12-23 11:59", reset, 0)}, "", "ada seven_day 0"},
		"at the bound":                 {[]Event{limit("ada@example.org", "2026-12-24 11:00", reset, 10)}, "", ""},
		"enough, though early":         {[]Event{limit("ada@example.org", "2026-12-22 11:00", reset, 50)}, "", ""},
		"the highest and not the last": {[]Event{limit("ada@example.org", "2026-12-23 11:00", reset, 50), limit("ada@example.org", "2026-12-24 11:00", reset, 1)}, "", ""},
		"no reset":                     {[]Event{limit("ada@example.org", "2026-12-24 11:00", "", 1)}, "", "ada seven_day 1"},
		"no number":                    {[]Event{none}, "", "ada  -"},
		"no number once":               {[]Event{none, limit("ada@example.org", "2026-12-24 11:00", reset, 1)}, "ada seven_day 1", ""},
		"no such limit":                {[]Event{off}, "", ""},
		"two accounts":                 {[]Event{limit("ada@example.org", "2026-12-24 11:00", reset, 1), limit("ada@example.org", "2026-12-24 11:00", "2026-12-25 07:00", 60)}, "ada seven_day 1", ""},
	} {
		if r := reported(t, c.events...); shown(r.Barely) != c.barely || shown(r.Unclear) != c.unclear {
			t.Errorf("%s: barely %q, unclear %q", name, shown(r.Barely), shown(r.Unclear))
		}
	}
}

func TestTokensOfPersonalAccounts(t *testing.T) {
	use := func(id, service string, complete, personal bool, counts map[Kind]int64) Event {
		return Event{ID: id, Email: "ada@example.org", Time: at("2026-12-22 10:00"), Fact: Tokens{Service: service, Personal: personal, Counts: counts, Complete: complete}}
	}
	other := use("1", "codex", true, true, map[Kind]int64{Total: 7})
	other.Email = "bo@example.org"
	r := reported(t,
		use("1", "codex", true, true, map[Kind]int64{Input: 4}), // before the total came
		use("1", "codex", true, true, map[Kind]int64{Total: 5, Input: 4}), use("1", "codex", true, true, map[Kind]int64{Total: 9, Input: 7, Output: 2}),
		use("1", "codex", true, true, map[Kind]int64{Total: 5, Input: 4}), use("2", "codex", true, true, map[Kind]int64{Total: 1, Input: 1}),
		use("3", "claude", false, true, map[Kind]int64{Total: 1}), use("4", "antigravity", true, true, map[Kind]int64{Input: 1}),
		use("5", "company", true, false, map[Kind]int64{Total: 1}), other,
		use("6", "huge", true, true, map[Kind]int64{Total: 1 << 62}), use("7", "huge", true, true, map[Kind]int64{Total: 1 << 62}), use("8", "huge", true, true, map[Kind]int64{Total: 1 << 62}))
	want := []Use{
		{"ada@example.org", "antigravity", map[Kind]int64{Input: 1}, false}, // the total is not known
		{"ada@example.org", "claude", map[Kind]int64{Total: 1}, false},
		{"ada@example.org", "codex", map[Kind]int64{Total: 10, Input: 8, Output: 2}, true},
		{"ada@example.org", "huge", map[Kind]int64{Total: maxSum}, true},
		{"bo@example.org", "codex", map[Kind]int64{Total: 7}, true},
	}
	if !reflect.DeepEqual(r.Personal, want) {
		t.Errorf("%v", r.Personal)
	}
	if len(r.Close)+len(r.Barely)+len(r.Unclear) != 0 {
		t.Error("tokens are in a list about limits")
	}
}

// A Collector stores events twice and in another order than they were made.
func TestOrderAndRepetitionChangeNothing(t *testing.T) {
	var events []Event
	for i, email := range []string{"ada@example.org", "bo@example.org", "cy@example.org"} {
		for h := range 6 {
			seen := fmt.Sprintf("2026-12-24 %02d:00", h)
			events = append(events, limit(email, seen, "2026-12-24 20:00", float64(i*40+h)),
				Event{ID: fmt.Sprint(h % 2), Email: email, Time: at(seen), Fact: Tokens{Service: "codex", Personal: true, Complete: h != 3, Counts: map[Kind]int64{Total: int64(h)}}})
		}
	}
	want := reported(t, events...)
	random := rand.New(rand.NewPCG(1, 2))
	for range 50 {
		mixed := append(slices.Clone(events), events[random.IntN(len(events)):]...)
		random.Shuffle(len(mixed), func(i, j int) { mixed[i], mixed[j] = mixed[j], mixed[i] })
		if got := reported(t, mixed...); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v\nwant %+v", got, want)
		}
	}
}

func TestASourceThatFailsGivesNoReport(t *testing.T) {
	broken := errors.New("broken")
	if _, err := Make(kept{err: broken}, staff{"a"}, week52, usual); !errors.Is(err, broken) {
		t.Error(err)
	}
	if _, err := Make(kept{}, staff(nil), week52, usual); err == nil {
		t.Error("no staff list, and still a report")
	}
}
