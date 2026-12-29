package rpc_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/people/peopletest"
	"github.com/arafathusayn/herdsman/internal/cloud/sqlite"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	"github.com/arafathusayn/herdsman/sdk/cloud"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	binding "github.com/arafathusayn/herdsman/sdk/rpc"
	"google.golang.org/protobuf/proto"
)

const (
	orchard = "project_orchard"
	meadow  = "project_meadow"
	desert  = "project_desert" // which does not exist
)

// farm is the full site with a repository in each project, by their projects.
func farm(t *testing.T) (*site, map[string]string) {
	t.Helper()
	s, repositories := full(t), map[string]string{orchard: "repository_orchard", meadow: "repository_meadow"}
	for project, repository := range repositories {
		s.thing("repository", repository)
		s.order("link.add", "includes", project, repository)
	}
	s.Clock.Add(time.Second)
	return s, repositories
}

// linked gives the first link that holds now, of one kind and from one thing. An empty to is
// for any other end.
func (s *site) linked(kind, from, to string) (out ontology.Link) {
	s.t.Helper()
	noError(s.t, s.store.Read(s.t.Context(), func(v sqlite.View) error {
		links, err := v.LinksFrom(from)
		for _, l := range links {
			if string(l.Kind) == kind && (to == "" || l.To == to) && out.To == "" {
				out = l
			}
		}
		return err
	}))
	if out.To == "" {
		s.t.Fatalf("no %s from %s to %s", kind, from, to)
	}
	return out
}

func (s *site) usageOf(name string) cloudv1beta1.UsageService {
	return cloudv1beta1.NewUsageServiceClient(s.as(name), s.server.URL)
}

// fact is some use as this test remembers it. project is empty for a report.
type fact struct {
	who, project, service string
	company               bool
	total, input          int64
	complete              bool
	at                    time.Time // of a record: when the work began
}

func (f fact) day() string { return f.at.UTC().Format(time.DateOnly) }

// sums adds facts up by hand, and writes them as written does.
func sums(facts []fact) string {
	type sum struct {
		total, input int64
		missing      bool
	}
	all := map[string]sum{}
	for _, f := range facts {
		account := "ACCOUNT_PERSONAL"
		if f.company {
			account = "ACCOUNT_COMPANY"
		}
		key := f.service + " " + account
		s := all[key]
		all[key] = sum{s.total + f.total, s.input + f.input, s.missing || !f.complete}
	}
	var out []string
	for _, key := range slices.Sorted(maps.Keys(all)) {
		out = append(out, fmt.Sprint(key, " ", all[key].total, " ", all[key].input, " ", !all[key].missing))
	}
	return strings.Join(out, "; ")
}

func written(uses []*cloudv1beta1.Use) string {
	var out []string
	for _, u := range uses {
		if u.GetTokens().Total == nil || u.GetTokens().Input == nil || u.GetTokens().Output != nil {
			out = append(out, "other kinds")
		}
		out = append(out, fmt.Sprint(u.GetService(), " ", u.GetAccount(), " ", u.GetTokens().GetTotal(), " ", u.GetTokens().GetInput(), " ", u.GetComplete()))
	}
	slices.Sort(out)
	return strings.Join(out, "; ")
}

// record is work in a project of somebody whose computer asks for the time now. It begins
// with the answer and lasts a second.
func (s *site) record(f fact) *cloudv1beta1.ProjectRecord {
	s.t.Helper()
	// Each entry in the audit has a date of its own, so the latest one can be after a clock
	// that stands still, and then there is no sample.
	s.Clock.Add(time.Second)
	now, err := s.work.Sample(s.t.Context())
	noError(s.t, err)
	member, repository := s.linked("member_of", s.ids[f.who], f.project), s.linked("includes", f.project, "")
	account := cloudv1beta1.Account_ACCOUNT_PERSONAL
	if f.company {
		account = cloudv1beta1.Account_ACCOUNT_COMPANY
	}
	s.orders++
	return &cloudv1beta1.ProjectRecord{
		SessionId: fmt.Sprint("session_", s.orders), Service: f.service, Model: "m", Day: now.Server.Format(time.DateOnly),
		ProjectId: f.project, MembershipGeneration: member.Generation, RepositoryId: repository.To, LinkGeneration: repository.Generation,
		RunId: fmt.Sprint("run_", s.orders), Account: account, Complete: f.complete, LastWorkMs: 1000,
		Sample: &cloudv1beta1.ClockSample{ServerTimeMs: now.Server.UnixMilli(), ClockRunId: now.Clock},
		Tokens: &cloudv1beta1.TokenCounts{Total: &f.total, Input: &f.input},
	}
}

func (s *site) send(who string, records ...*cloudv1beta1.ProjectRecord) ([]string, error) {
	res, err := s.usageOf(who).SendProjectRecords(s.t.Context(), &cloudv1beta1.SendProjectRecordsRequest{Records: records})
	var out []string
	for _, v := range res.GetVerdicts() {
		out = append(out, strings.TrimPrefix(v.String(), "RECORD_VERDICT_"))
	}
	return out, err
}

// works lets somebody work for a while, and gives what they did. It begins now, or at the
// time that f has.
func (s *site) works(f fact) fact {
	s.t.Helper()
	r := s.record(f)
	if !f.at.IsZero() {
		r.Sample.ServerTimeMs, r.Day = f.at.UnixMilli(), f.day()
	}
	f.at = time.UnixMilli(r.GetSample().GetServerTimeMs())
	s.Clock.Add(5 * time.Second)
	if got, err := s.send(f.who, r); err != nil || !slices.Equal(got, []string{"ACCEPTED"}) {
		s.t.Fatalf("%+v: %v, %v", f, got, err)
	}
	return f
}

// since is the start of the present term of an admin, from the links themselves.
func (s *site) since(who, project string) (out time.Time) {
	s.t.Helper()
	noError(s.t, s.store.Read(s.t.Context(), func(v sqlite.View) error {
		links, err := v.LinksFrom(s.ids[who])
		for _, l := range links {
			if l.Kind == ontology.ProjectAdmin && l.To == project {
				out = time.UnixMilli(l.Since)
			}
		}
		return err
	}))
	return out
}

// sees says by the cells of the table whether somebody gets a fact. role is whether they get
// it for what they are, and not because it is their own.
func (r table) sees(s *site, action, who string, f fact) (any, role bool) {
	cells := r.cells[action]
	role = who == "admin" && cells["admin"] == "yes"
	if who == "lead" && cells["lead"] == "since-role" && f.project != "" {
		since := s.since(who, f.project)
		role = !since.IsZero() && f.at.After(since)
	}
	return role || f.who == who && cells["owner"] == "yes", role
}

// season is a farm in which everybody worked on two days, partly before the lead became the
// admin. It also gives the reports that their computers sent.
func season(t *testing.T) (s *site, records, reports []fact) {
	t.Helper()
	s, _ = farm(t)
	rng := rand.New(rand.NewPCG(3, 4))
	s.unlink("admin_of", "lead", orchard)
	s.link("member_of", "lead", orchard)
	some := func(who, project string) fact {
		return fact{who: who, project: project, service: []string{"claude", "codex"}[rng.IntN(2)], company: rng.IntN(2) == 0,
			total: rng.Int64N(1000), input: rng.Int64N(100), complete: rng.IntN(6) > 0}
	}
	kept := usage.NewReports(s.store.Usage())
	for round := range 24 {
		s.Clock.Add(time.Duration(30+rng.IntN(60)) * time.Minute)
		for name := range s.tokens {
			s.enter(name) // The sign-ins end after a day.
		}
		if round == 10 {
			s.link("admin_of", "lead", orchard)
			// In the very millisecond of the appointment, and in the next one.
			for _, later := range []time.Duration{0, time.Millisecond} {
				f := some("member", orchard)
				f.at = s.since("lead", orchard).Add(later)
				records = append(records, s.works(f))
			}
		}
		for _, who := range []string{"member", "target", "lead", "outsider"} {
			if rng.IntN(3) == 0 {
				records = append(records, s.works(some(who, projectOfEach[who])))
			}
			if rng.IntN(3) == 0 {
				f := some(who, "")
				f.at = s.Clock.Now()
				account := usage.Personal
				if f.company {
					account = usage.Company
				}
				if refused, err := kept.Keep(t.Context(), s.ids[who], []usage.Report{{ID: fmt.Sprint("r", len(reports)), Time: f.at, Fact: usage.Tokens{
					Service: f.service, Account: account, Tally: usage.Tally{Counts: usage.Counts{usage.Total: f.total, usage.Input: f.input}, Complete: f.complete},
				}}}); err != nil || refused > 0 {
					t.Fatal(refused, err)
				}
				reports = append(reports, f)
			}
		}
	}
	return s, records, reports
}

// asked are the questions about these facts: each day and all of them, about everybody, one
// person or one who does not exist.
func (s *site) asked(facts []fact, ask func(first, last, whom, id string)) {
	days := map[string]bool{}
	for _, f := range facts {
		days[f.day()] = true
	}
	all := slices.Sorted(maps.Keys(days))
	if len(all) < 2 {
		s.t.Fatal("the work was all on one day")
	}
	spans := [][2]string{{all[0], all[len(all)-1]}, {"2001-01-01", "2001-12-31"}}
	for _, day := range all {
		spans = append(spans, [2]string{day, day})
	}
	for _, span := range spans {
		ask(span[0], span[1], "", "")
		ask(span[0], span[1], "unknown", "person_unknown")
		for _, whom := range callers[1:] {
			ask(span[0], span[1], whom, s.ids[whom])
		}
	}
}

// What each kind of person sees of the work in projects is what somebody finds who goes
// through the facts one by one with the table of rights in their hand.
func TestTheWorkInProjectsGoesByTheTable(t *testing.T) {
	rights := readTable(t)
	s, facts, _ := season(t)
	rowsSeen, left := 0, 0
	for _, who := range callers[1:] {
		for _, project := range []string{"", orchard, meadow, desert} {
			s.asked(facts, func(first, last, whom, id string) {
				name := fmt.Sprintf("%s about %q in %q from %s to %s", who, whom, project, first, last)
				rows, totals := map[string][]fact{}, map[string][]fact{}
				want := map[string]string{}
				for _, f := range facts {
					if f.day() < first || f.day() > last || project != "" && f.project != project || whom != "" && f.who != whom {
						continue
					}
					any, role := rights.sees(s, "usage.read", who, f)
					if any {
						key := f.project + " " + s.ids[f.who]
						rows[key] = append(rows[key], f)
						if _, there := totals[f.project]; !there {
							totals[f.project] = nil
						}
					} else if f.who == "member" && who == "lead" {
						left++
					}
					if role {
						totals[f.project] = append(totals[f.project], f)
					}
				}
				for key, facts := range rows {
					want["row "+key] = sums(facts)
				}
				for of, facts := range totals {
					since := s.since(who, of)
					switch {
					case who == "admin":
						want["total "+of] = "since 0: " + sums(facts)
					case !since.IsZero():
						want["total "+of] = fmt.Sprintf("since %d: %s", since.UnixMilli(), sums(facts))
					}
				}
				for _, size := range []int32{0, 1, 2} {
					got, order, token := map[string]string{}, []string{}, ""
					for {
						page, err := s.usageOf(who).ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{
							Period: &cloudv1beta1.Period{FirstDay: first, LastDay: last}, ProjectId: project, PersonId: id, PageSize: size, PageToken: token})
						if err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						on := map[string]bool{}
						for _, r := range page.GetRows() {
							key := r.GetProjectId() + " " + r.GetPersonId()
							order, on[r.GetProjectId()] = append(order, key), true
							got["row "+key] = written(r.GetUses())
							if r.GetSetAside() != 0 {
								t.Errorf("%s: %v", name, r)
							}
						}
						for _, total := range page.GetTotals() {
							if !on[total.GetProjectId()] {
								t.Errorf("%s: a total of %s without a row", name, total.GetProjectId())
							}
							got["total "+total.GetProjectId()] = fmt.Sprintf("since %d: %s", total.GetSinceMs(), written(total.GetUses()))
						}
						if token = page.GetNextPageToken(); token == "" {
							break
						}
						if len(page.GetRows()) != int(size) {
							t.Fatalf("%s: a page has %d rows", name, len(page.GetRows()))
						}
					}
					if !maps.Equal(got, want) || !slices.IsSorted(order) || len(order) != len(rows) {
						t.Fatalf("%s in pages of %d:\n got %v\nwant %v\norder %v", name, size, got, want, order)
					}
					rowsSeen += len(order)
				}
			})
		}
	}
	if rowsSeen < 100 || left == 0 {
		t.Errorf("only %d rows were seen, and %d facts are from before the term", rowsSeen, left)
	}
}

// The same for what the computers reported about people. It names no project, so no role in
// one shows it.
func TestTheUsageOfPeopleGoesByTheTable(t *testing.T) {
	rights := readTable(t)
	s, _, facts := season(t)
	rowsSeen := 0
	for _, who := range callers[1:] {
		s.asked(facts, func(first, last, whom, id string) {
			name := fmt.Sprintf("%s about %q from %s to %s", who, whom, first, last)
			rows, days, want, all := map[string][]fact{}, map[string]map[string]bool{}, map[string]string{}, []fact(nil)
			for _, f := range facts {
				if f.day() < first || f.day() > last || whom != "" && f.who != whom {
					continue
				}
				if any, _ := rights.sees(s, "usage.read", who, f); any {
					key := s.ids[f.who]
					if days[key] == nil {
						days[key] = map[string]bool{}
					}
					days[key][f.day()] = true
					rows[key], all = append(rows[key], f), append(all, f)
				}
			}
			for key, facts := range rows {
				want[key] = fmt.Sprint(len(days[key]), " days: ", sums(facts))
			}
			total := ""
			if who == "admin" {
				total = sums(all)
			}
			for _, size := range []int32{0, 1, 2} {
				got, order, token := map[string]string{}, []string{}, ""
				for {
					page, err := s.usageOf(who).ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{
						Period: &cloudv1beta1.Period{FirstDay: first, LastDay: last}, PersonId: id, PageSize: size, PageToken: token})
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					for _, p := range page.GetPeople() {
						order = append(order, p.GetPersonId())
						got[p.GetPersonId()] = fmt.Sprint(p.GetDays(), " days: ", written(p.GetUses()))
					}
					if written(page.GetTotal()) != total {
						t.Fatalf("%s: the total is %s, want %s", name, written(page.GetTotal()), total)
					}
					if token = page.GetNextPageToken(); token == "" {
						break
					}
				}
				if !maps.Equal(got, want) || !slices.IsSorted(order) || len(order) != len(rows) {
					t.Fatalf("%s in pages of %d:\n got %v\nwant %v", name, size, got, want)
				}
				rowsSeen += len(order)
			}
		})
	}
	if rowsSeen < 50 {
		t.Errorf("only %d rows were seen", rowsSeen)
	}
}

// Sums have a right of their own. That it is asked for, and by whom, is in the audit.
func TestTheAuditNamesTheRightToTotals(t *testing.T) {
	s, _ := farm(t)
	s.works(fact{who: "member", project: orchard, service: "claude", total: 7, input: 1, complete: true})
	s.Clock.Add(5 * time.Second)
	day := s.Clock.Now().UTC().Format(time.DateOnly)
	period := &cloudv1beta1.Period{FirstDay: day, LastDay: day}
	for _, who := range []string{"admin", "lead", "member"} {
		for call, ask := range map[string]func() error{
			"people": func() error {
				_, err := s.usageOf(who).ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: period})
				return err
			},
			"work": func() error {
				_, err := s.usageOf(who).ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{Period: period})
				return err
			},
		} {
			before := len(s.audit())
			noError(t, ask())
			all, actions := s.audit(), []string{}
			for _, e := range all[:len(all)-before] { // The newest one is first.
				if e.Actor != s.ids[who] {
					t.Errorf("%s about %s: an entry of %s", who, call, e.Actor)
				}
				actions = append(actions, e.Action+" "+e.Object)
			}
			if slices.Sort(actions); !slices.Equal(actions, []string{"usage.read list", "usage.total list"}) {
				t.Errorf("%s about %s: %q", who, call, actions)
			}
		}
	}
}

// All that a report can say about a limit comes out.
func TestALimitComesOutWhole(t *testing.T) {
	s, _ := farm(t)
	now, half := s.Clock.Now().UTC().Truncate(time.Hour), 42.5
	_, err := usage.NewReports(s.store.Usage()).Keep(t.Context(), s.ids["member"], []usage.Report{
		{ID: "a", Time: now, Fact: usage.Limit{Service: "claude", Account: usage.Company, Name: "Extra <b>", Window: 5 * time.Hour, Used: &half, ResetsAt: now.Add(time.Hour), Applies: true}},
		{ID: "b", Time: now, Fact: usage.Limit{Service: "codex", Account: usage.Personal}},
		{ID: "c", Time: now, Fact: usage.Tokens{Service: "codex", Account: usage.Personal, Tally: usage.Tally{Counts: usage.Counts{usage.Output: 1, usage.CacheRead: 2, usage.CacheWrite: 0}}}},
	})
	noError(t, err)
	day := now.Format(time.DateOnly)
	res, err := s.usageOf("member").ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: &cloudv1beta1.Period{FirstDay: day, LastDay: day}})
	noError(t, err)
	want := &cloudv1beta1.ListPeopleUsageResponse{People: []*cloudv1beta1.PersonUsage{{
		PersonId: s.ids["member"], Days: 1,
		Uses: []*cloudv1beta1.Use{{Service: "codex", Account: cloudv1beta1.Account_ACCOUNT_PERSONAL, Tokens: &cloudv1beta1.TokenCounts{Output: proto.Int64(1), CacheRead: proto.Int64(2), CacheWrite: proto.Int64(0)}}},
		Limits: []*cloudv1beta1.LimitReading{
			{Service: "claude", Account: cloudv1beta1.Account_ACCOUNT_COMPANY, Limit: "Extra <b>", WindowSeconds: 18000, UsedPercent: &half, ResetsAtMs: now.Add(time.Hour).UnixMilli()},
			{Service: "codex", Account: cloudv1beta1.Account_ACCOUNT_PERSONAL, DoesNotApply: true},
		},
	}}}
	if !proto.Equal(res, want) {
		t.Errorf("%v\nwant %v", res, want)
	}
}

// Each record has a verdict of its own, in the order in which they came, and a bad one
// spoils no other.
func TestEachRecordHasItsVerdict(t *testing.T) {
	s, _ := farm(t)
	s.Clock.Add(time.Second)
	good := func() *cloudv1beta1.ProjectRecord {
		return s.record(fact{who: "member", project: orchard, service: "claude", total: 7, input: 1, complete: true})
	}
	var records []*cloudv1beta1.ProjectRecord
	var want []string
	for _, c := range []struct {
		verdict string
		change  func(*cloudv1beta1.ProjectRecord)
	}{
		{"ACCEPTED", func(*cloudv1beta1.ProjectRecord) {}},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Day = "soon" }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Day = "2001-01-01" }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Account = 0 }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Account = 7 }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Tokens.Total = proto.Int64(-1) }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.LastWorkMs = math.MaxInt64 / 1000 }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.FirstWorkMs = math.MinInt64 }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Sample.TookMs = math.MaxInt64 }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.Sample = nil }},
		{"UNREADABLE", func(r *cloudv1beta1.ProjectRecord) { r.SessionId = "" }},
		{"OUTSIDE", func(r *cloudv1beta1.ProjectRecord) { r.MembershipGeneration = 2 }},
		{"OUTSIDE", func(r *cloudv1beta1.ProjectRecord) { r.LinkGeneration = 2 }},
		{"OUTSIDE", func(r *cloudv1beta1.ProjectRecord) { r.ProjectId = meadow }},
		{"OUTSIDE", func(r *cloudv1beta1.ProjectRecord) { r.RepositoryId = "repository_none" }},
		{"STALE", func(r *cloudv1beta1.ProjectRecord) { r.Sample.ClockRunId = "clock_other" }},
		{"AHEAD", func(r *cloudv1beta1.ProjectRecord) { r.LastWorkMs = 60_000 }},
		{"ACCEPTED", func(r *cloudv1beta1.ProjectRecord) { r.Tokens = nil }},
	} {
		r := good()
		c.change(r)
		records, want = append(records, r), append(want, c.verdict)
	}
	s.Clock.Add(5 * time.Second)
	for range 2 { // They can come again after a lost answer.
		before := len(s.audit())
		got, err := s.send("member", records...)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%v\nwant %v, %v", got, want, err)
		}
		if lines := s.audit(); len(lines) != before+1 || lines[0].Actor != s.ids["member"] || lines[0].Object != s.ids["member"] || lines[0].Action != "usage.send" || strings.Contains(lines[0].Rule, ":") {
			t.Errorf("the audit has %+v", lines[0])
		}
	}
	// The same record from somebody else is about their own membership.
	if got, err := s.send("target", records[0]); err != nil || !slices.Equal(got, []string{"ACCEPTED"}) {
		t.Errorf("the target sends the same: %v, %v", got, err)
	}
	if got, err := s.send("outsider", records[0]); err != nil || !slices.Equal(got, []string{"OUTSIDE"}) {
		t.Errorf("the outsider sends the same: %v, %v", got, err)
	}
	day := records[0].GetDay()
	res, err := s.usageOf("member").ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{Period: &cloudv1beta1.Period{FirstDay: day, LastDay: day}})
	if err != nil || len(res.GetRows()) != 1 || res.GetRows()[0].GetPersonId() != s.ids["member"] || res.GetRows()[0].GetUses()[0].GetTokens().GetTotal() != 7 || len(res.GetTotals()) != 0 {
		t.Errorf("%v, %v", res, err)
	}
	late := good()
	s.Clock.Add(8 * 24 * time.Hour)
	s.enter("member")
	if got, err := s.send("member", late); err != nil || !slices.Equal(got, []string{"LATE"}) {
		t.Errorf("after eight days: %v, %v", got, err)
	}
}

// Who may send is asked in the transaction that keeps the records, and nothing is kept
// without its entry in the audit.
func TestRecordsAreKeptOnlyByTheRights(t *testing.T) {
	s, _ := farm(t)
	s.Clock.Add(time.Second)
	r := s.record(fact{who: "member", project: orchard, service: "claude", total: 7, input: 1, complete: true})
	s.Clock.Add(5 * time.Second)
	kept := func() (n int) {
		noError(t, s.store.Usage().EachEntry(t.Context(), "", usage.Question{May: usage.Filter{All: true}, In: usage.Period{From: s.Clock.Now().AddDate(-1, 0, 0), To: s.Clock.Now().AddDate(1, 0, 0)}},
			func(usage.Entry) error { n++; return nil }))
		return n
	}
	_, err := s.send("nobody", r)
	wantCode(t, "nobody", err, cloud.NotSignedIn)
	if _, err = s.send("member", make([]*cloudv1beta1.ProjectRecord, 1001)...); cloud.CodeOf(err) != cloud.Invalid || field(err) != "records" {
		t.Errorf("1,001 records: %v names %q", err, field(err))
	}
	many := make([]*cloudv1beta1.ProjectRecord, 1000)
	for i := range many {
		many[i] = &cloudv1beta1.ProjectRecord{}
	}
	if got, err := s.send("member", many...); err != nil || len(got) != 1000 {
		t.Errorf("1,000 records: %d verdicts, %v", len(got), err)
	}
	s.Clock.Correct(-time.Hour)
	_, err = s.send("member", r)
	wantCode(t, "while nobody knows the time", err, cloud.Unavailable)
	s.Clock.Correct(time.Hour)
	who, err := s.Authenticate(t.Context(), s.tokens["member"].Access)
	noError(t, err)
	noError(t, s.EndAccess(t.Context(), s.ids["member"]))
	before := len(s.audit())
	if got, err := s.figures.Send(t.Context(), who, make([]usage.Record, 1)); !errors.Is(err, people.ErrNotSignedIn) || got != nil {
		t.Errorf("after the end: %v, %v", got, err)
	}
	if _, err := s.figures.People(t.Context(), who, figures.AboutPeople{Days: figures.Days{First: "2026-12-28", Last: "2026-12-28"}}, figures.Page{}); !errors.Is(err, people.ErrNotSignedIn) {
		t.Errorf("a list of people after the end: %v", err)
	}
	if _, err := s.figures.Work(t.Context(), who, figures.AboutWork{Days: figures.Days{First: "2026-12-28", Last: "2026-12-28"}}, figures.Page{}); !errors.Is(err, people.ErrNotSignedIn) {
		t.Errorf("a list of work after the end: %v", err)
	}
	if len(s.audit()) != before || kept() != 0 {
		t.Errorf("%d entries for nobody, and %d records are kept", len(s.audit())-before, kept())
	}
	// Whoever makes the change by hand does not get around the question.
	asked := errors.New("asked")
	_, err = s.work.On(s.store.Figures().Asked(func(context.Context) ([]entry, error) { return nil, asked })).
		Accept(t.Context(), usage.Source{Person: s.ids["target"], Installation: "mac"}, nil)
	if !errors.Is(err, asked) {
		t.Error(err)
	}
}

// An answer by a right that is lost before it goes out stays here. Asked again, the Cloud
// answers by what holds now. Whoever sent records hears that they are kept.
func TestALostRightDropsAnAnswerAboutUsage(t *testing.T) {
	s, _ := farm(t)
	s.works(fact{who: "member", project: orchard, service: "claude", total: 7, input: 1, complete: true})
	s.Clock.Add(5 * time.Second)
	day := s.Clock.Now().UTC().Format(time.DateOnly)
	period := &cloudv1beta1.Period{FirstDay: day, LastDay: day}
	for name, ask := range map[string]func() (int, error){
		"work": func() (int, error) {
			res, err := s.usageOf("lead").ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{Period: period})
			return len(res.GetRows()), err
		},
		"people": func() (int, error) {
			res, err := s.usageOf("lead").ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: period})
			return len(res.GetPeople()), err
		},
	} {
		s.at(beforeSend, func() { s.unlink("admin_of", "lead", orchard) })
		if n, err := ask(); n != 0 || cloud.CodeOf(err) != again {
			t.Errorf("%s: %d rows, %v", name, n, err)
		}
		if n, err := ask(); err != nil || name == "work" && n != 0 {
			t.Errorf("%s, asked again: %d rows, %v", name, n, err)
		}
		s.link("admin_of", "lead", orchard)
	}
	r := s.record(fact{who: "member", project: orchard, service: "claude", total: 7, input: 1, complete: true})
	s.Clock.Add(5 * time.Second)
	s.at(beforeSend, func() { s.unlink("member_of", "member", orchard) })
	if got, err := s.send("member", r); err != nil || !slices.Equal(got, []string{"ACCEPTED"}) {
		t.Errorf("records that are kept: %v, %v", got, err)
	}
}

// believing says yes to everybody, so that only the rights are left to say no.
type believing struct{ *people.Service }

func (believing) Confirm(people.View, people.Subject) error { return nil }

// A computer that reports brings no session. Its person and their rights are asked again in
// the write, because the request can have begun before their access ended.
func TestAReportIsKeptOnlyByTheRights(t *testing.T) {
	s, _ := farm(t)
	rights, err := guard.Table()
	noError(t, err)
	trusting, err := figures.New(t.Context(), figures.Options{Policy: rights, Store: s.store.Figures(), SignIns: believing{s.Service}, Measure: s.measure,
		Rules: func() *usage.Projects { return s.work }})
	noError(t, err)
	kept := func(name string) (n int64) {
		noError(t, s.store.Usage().EachReport(t.Context(), usage.Question{May: usage.Filter{Owner: s.ids[name]}, In: usage.Period{From: s.Clock.Now().AddDate(-1, 0, 0), To: s.Clock.Now().AddDate(1, 0, 0)}},
			func(usage.Kept) error { n++; return nil }))
		return n
	}
	enter := func(name string) people.Subject {
		who, err := s.AuthenticateUsage(t.Context(), s.Google.Token(s.Proof(name, "nonce")))
		noError(t, err)
		return who
	}
	ids := 0
	report := func(f *figures.Figures, who people.Subject) error {
		ids++
		_, err := usage.NewReports(f.Reports(who)).Keep(t.Context(), who.Person(), []usage.Report{{ID: fmt.Sprint(ids), Time: s.Clock.Now(), Fact: usage.Active{}}})
		return err
	}
	begun := len(s.audit())
	who := map[string]people.Subject{}
	for _, name := range []string{"admin", "lead", "member", "outsider"} {
		who[name] = enter(name)
		if err := report(s.figures, who[name]); err != nil || kept(name) != 1 {
			t.Errorf("%s: %v, and %d are kept", name, err, kept(name))
		}
	}
	noError(t, s.EndAccess(t.Context(), s.ids["member"]))
	noError(t, s.Remove(t.Context(), s.ids["outsider"]))
	// The token runs out while the reports are written. The clock of its holder may be a minute off.
	late := enter("lead")
	if err := s.figures.Reports(late).WriteReports(t.Context(), func(tx usage.ReportTx) error {
		s.Clock.Add(62 * time.Minute)
		return tx.PutReport(usage.Kept{Person: late.Person(), ID: "late", Fact: usage.Active{}, Seen: []time.Time{s.Clock.Now()}})
	}); !errors.Is(err, people.ErrNotSignedIn) || people.ReasonOf(err) != people.Expired || kept("lead") != 1 {
		t.Errorf("a token that ran out during the write: %v, and %d are kept", err, kept("lead"))
	}
	s.Clock.Add(-62 * time.Minute)
	changes := len(s.audit())
	if changes != begun+2 {
		t.Errorf("%d entries, want one for each of the two changes", changes-begun)
	}
	if err := report(s.figures, who["member"]); people.ReasonOf(err) != people.AccessEnded {
		t.Errorf("after the end: %v", err)
	}
	if err := report(s.figures, who["outsider"]); people.ReasonOf(err) != people.PersonRemoved {
		t.Errorf("after the removal: %v", err)
	}
	if n := len(s.audit()); n != changes {
		t.Errorf("%d entries for somebody who is not signed in", n-changes)
	}
	// Whose access ended has rights again with the next sign-in, and a removed one has none.
	if err := report(trusting, who["member"]); err != nil || kept("member") != 2 {
		t.Errorf("the rights of somebody who came back: %v", err)
	}
	if err := report(trusting, who["outsider"]); !errors.Is(err, access.ErrDenied) || kept("outsider") != 1 {
		t.Errorf("the rights of somebody who was removed: %v", err)
	}
	all := s.audit()
	last := all[0] // The newest one is first.
	if len(all) != changes+1 || last.Actor != s.ids["outsider"] || last.Action != "usage.send" || !strings.HasPrefix(last.Rule, "refused:") {
		t.Errorf("%d entries for a refusal, the last is %+v", len(all)-changes, last)
	}
	// It is a store that only takes.
	none := func() { t.Error("it shows what is kept") }
	store := s.figures.Reports(who["admin"])
	if err := store.EachReport(t.Context(), usage.Question{May: usage.Filter{All: true}}, func(usage.Kept) error { none(); return nil }); !errors.Is(err, access.ErrDenied) {
		t.Error(err)
	}
	if err := store.EachRoom(t.Context(), usage.Filter{All: true}, func(string, int64) { none() }); !errors.Is(err, access.ErrDenied) {
		t.Error(err)
	}
}

func TestAQuestionAboutUsageWithAWrongField(t *testing.T) {
	s, _ := farm(t)
	c, before := s.usageOf("admin"), len(s.audit())
	period := func(first, last string) *cloudv1beta1.Period {
		return &cloudv1beta1.Period{FirstDay: first, LastDay: last}
	}
	good := period("2026-12-28", "2026-12-28")
	for _, q := range []struct {
		field           string
		in              *cloudv1beta1.Period
		project, person string
		size            int32
	}{
		{"period", nil, "", "", 0}, {"period", period("2026-12-28", ""), "", "", 0}, {"period", period("2026-12-28", "2026-12-27"), "", "", 0},
		{"period", period("2026-12-28", "2026-12-28T00:00:00Z"), "", "", 0}, {"period", period("2026-2-1", "2026-12-28"), "", "", 0},
		{"period", period("2026-01-01", "2027-01-02"), "", "", 0}, {"person_id", good, "", "ann@example.org", 0}, {"page_size", good, "", "", -1},
		{"project_id", good, "person_1", "", 0},
	} {
		_, err := c.ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{Period: q.in, ProjectId: q.project, PersonId: q.person, PageSize: q.size})
		if wantCode(t, q.field, err, cloud.Invalid); field(err) != q.field {
			t.Errorf("%v names %q", q, field(err))
		}
		if q.project != "" {
			continue
		}
		_, err = c.ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: q.in, PersonId: q.person, PageSize: q.size})
		if wantCode(t, q.field, err, cloud.Invalid); field(err) != q.field {
			t.Errorf("%v names %q", q, field(err))
		}
	}
	if len(s.audit()) != before {
		t.Error("it is in the audit")
	}
	_, err := c.ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: period("2028-01-01", "2028-12-31")}) // 366 days
	noError(t, err)
}

// While a list of usage is read, everything else goes on. Other lists wait for their turn, of
// each person at most one, and whoever leaves is not waited for.
func TestAListOfUsageHoldsUpNobodyElse(t *testing.T) {
	s, _ := farm(t)
	s.works(fact{who: "member", project: orchard, service: "claude", total: 7, input: 1, complete: true})
	record := s.record(fact{who: "member", project: orchard, service: "claude", total: 9, input: 1, complete: true})
	s.Clock.Add(5 * time.Second)
	usageOf := func(name string) error {
		who, err := s.AuthenticateUsage(t.Context(), s.Google.Token(s.Proof(name, "nonce")))
		if err == nil {
			_, err = usage.NewReports(s.figures.Reports(who)).Keep(t.Context(), who.Person(), []usage.Report{{ID: "one", Time: s.Clock.Now(), Fact: usage.Active{}}})
		}
		return err
	}
	noError(t, errors.Join(usageOf("member"), usageOf("admin")))
	inside, hold := make(chan bool, 1), make(chan bool)
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	s.measure.Person = func(usage.PersonUse) int { // It is called in the middle of the reading.
		select {
		case inside <- true:
		default:
		}
		<-hold
		return 1
	}
	s.serve(s.Service, s.store.Directory())
	day := s.Clock.Now().UTC()
	year := &cloudv1beta1.Period{FirstDay: day.AddDate(-1, 0, 1).Format(time.DateOnly), LastDay: day.Format(time.DateOnly)}
	done := make(chan error, 10)
	list := func(ctx context.Context, name string) {
		_, err := s.usageOf(name).ListPeopleUsage(ctx, &cloudv1beta1.ListPeopleUsageRequest{Period: year})
		done <- err
	}
	work := func(ctx context.Context, name string) {
		_, err := s.usageOf(name).ListProjectUsage(ctx, &cloudv1beta1.ListProjectUsageRequest{Period: year})
		done <- err
	}
	soon := func(what string, end <-chan error) error {
		t.Helper()
		select {
		case err := <-end:
			return err
		case <-time.After(4 * time.Second): // The others wait for 5.
			t.Fatalf("%s waits for a list of usage", what)
			return nil
		}
	}
	go list(t.Context(), "admin")
	<-inside
	waiting := time.Now()
	go list(t.Context(), "admin") // One of these two waits, and there is no place for the other.
	for what, third := range []func(context.Context, string){list, work} {
		go third(t.Context(), "admin")
		err := soon("the third list of one person", done)
		var failure *binding.Error
		if wantCode(t, "the third list of one person", err, cloud.Unavailable); !errors.As(err, &failure) || cloud.RetryAfter(err) != 5*time.Second {
			t.Errorf("%d: it says %v, and to wait %v", what, err, cloud.RetryAfter(err))
		}
	}
	go list(t.Context(), "lead")
	leaves, leave := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer leave()
	go list(leaves, "member")
	if err := soon("whoever leaves", done); err == nil {
		t.Error("somebody who left has an answer")
	}
	for what, do := range map[string]func() error{
		"a sign-in": func() error {
			challenge := s.Challenge()
			_, err := s.Service.Exchange(t.Context(), challenge, s.Google.Token(s.Proof("target", s.Home.Nonce(challenge))), peopletest.Computer)
			return err
		},
		"a question who somebody is": func() error {
			_, err := s.sessions("member").WhoAmI(t.Context(), &cloudv1beta1.WhoAmIRequest{})
			return err
		},
		"the health": func() error { _, err := s.store.Status(t.Context()); return err },
		"a report":   func() error { return usageOf("member") },
		"a record": func() error {
			if got, err := s.send("member", record); err != nil || !slices.Equal(got, []string{"ACCEPTED"}) {
				return fmt.Errorf("%v, %w", got, err)
			}
			return nil
		},
	} {
		s.Clock.Add(5 * time.Second) // The dates of the audit are ahead of a clock that stands still.
		end := make(chan error, 1)
		go func() { end <- do() }()
		if err := soon(what, end); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	inTime := time.Since(waiting) < 4*time.Second // On a very slow machine their wait can be over.
	release()
	for range 3 {
		if err := <-done; err != nil && inTime {
			t.Errorf("one who waited: %v", err)
		}
	}
	if list(t.Context(), "member"); <-done != nil || len(s.troubles) != 0 {
		t.Errorf("the turn did not come back: %v", s.troubles)
	}
}

// An answer has at most 4 MiB. A page ends earlier for it, no row gets lost, and one row
// that is too large says that the period has to be shorter.
func TestAnAnswerAboutUsageFits(t *testing.T) {
	s, _ := farm(t)
	kept, now := usage.NewReports(s.store.Usage()), s.Clock.Now()
	day := now.UTC().Format(time.DateOnly)
	for i, who := range []string{"member", "target", "outsider"} {
		var all []usage.Report
		for j := range 120 * (i + 1) {
			all = append(all, usage.Report{ID: fmt.Sprint(j), Time: now, Fact: usage.Limit{Service: "claude", Account: usage.Company, Name: fmt.Sprint(j) + strings.Repeat("<", 6000), Applies: true}})
		}
		_, err := kept.Keep(t.Context(), s.ids[who], all)
		noError(t, err)
	}
	list := func(who string, token string) (*cloudv1beta1.ListPeopleUsageResponse, error) {
		return s.usageOf(who).ListPeopleUsage(t.Context(), &cloudv1beta1.ListPeopleUsageRequest{Period: &cloudv1beta1.Period{FirstDay: day, LastDay: day}, PageToken: token})
	}
	limits, pages := map[string]int{}, 0
	for token := ""; ; pages++ {
		page, err := list("admin", token)
		noError(t, err)
		if size := proto.Size(page); size > 4<<20 {
			t.Errorf("a page has %d bytes", size)
		}
		for _, p := range page.GetPeople() {
			limits[p.GetPersonId()] += len(p.GetLimits())
		}
		if token = page.GetNextPageToken(); token == "" {
			break
		}
	}
	if want := map[string]int{s.ids["member"]: 120, s.ids["target"]: 240, s.ids["outsider"]: 360}; !maps.Equal(limits, want) || pages == 0 {
		t.Errorf("%v in %d pages, want %v", limits, pages+1, want)
	}
	var more []usage.Report
	for j := range 900 {
		more = append(more, usage.Report{ID: fmt.Sprint("more", j), Time: now, Fact: usage.Limit{Service: "claude", Account: usage.Company, Name: fmt.Sprint(j) + strings.Repeat("x", 6000), Applies: true}})
	}
	_, err := kept.Keep(t.Context(), s.ids["member"], more)
	noError(t, err)
	_, err = list("member", "")
	if wantCode(t, "somebody with too many limits", err, cloud.Invalid); field(err) != "period" {
		t.Errorf("it names %q", field(err))
	}
	if _, err = list("target", ""); err != nil {
		t.Errorf("somebody else: %v", err)
	}
	// So many that they are not even kept in memory for the answer.
	for i := range 4 {
		for j := range more {
			more[j].ID = fmt.Sprint("most", i, "-", j)
			l := more[j].Fact.(usage.Limit)
			l.Name = fmt.Sprint(i, "-", j) + strings.Repeat("y", 6000)
			more[j].Fact = l
		}
		_, err := kept.Keep(t.Context(), s.ids["member"], more)
		noError(t, err)
	}
	for _, who := range []string{"member", "admin"} {
		page, err := list(who, "")
		if wantCode(t, "far too many limits", err, cloud.Invalid); field(err) != "period" || len(page.GetPeople()) != 0 {
			t.Errorf("%s: it names %q, with %d people", who, field(err), len(page.GetPeople()))
		}
	}
}

// The rows of a page and the sums of its projects fit together, for any measure.
func TestAPageOfWorkFitsWithItsTotals(t *testing.T) {
	s, _ := farm(t)
	s.Clock.Add(time.Second)
	var facts []fact
	for _, who := range []string{"member", "target", "outsider"} {
		facts = append(facts, s.works(fact{who: who, project: projectOfEach[who], service: "claude", total: 1, input: 1, complete: true}))
	}
	want := []string{}
	for _, f := range facts {
		want = append(want, f.project+" "+s.ids[f.who])
	}
	slices.SortFunc(want, cmp.Compare[string])
	for most := 1; most <= 12; most++ {
		s.measure = figures.Measure{Most: most, Person: func(usage.PersonUse) int { return 1 }, Uses: func([]usage.Use) int { return 1 },
			Work: func(usage.MemberUse) int { return 2 }, Total: func(figures.ProjectTotal) int { return 3 }}
		s.serve(s.Service, s.store.Directory())
		got := []string{}
		for token := ""; ; {
			page, err := s.usageOf("admin").ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{Period: &cloudv1beta1.Period{FirstDay: facts[0].day(), LastDay: facts[0].day()}, PageToken: token})
			if most < 5 {
				if cloud.CodeOf(err) != cloud.Invalid || field(err) != "period" {
					t.Errorf("with %d: %v", most, err)
				}
				got = want
				break
			}
			noError(t, err)
			for _, r := range page.GetRows() {
				got = append(got, r.GetProjectId()+" "+r.GetPersonId())
			}
			if 2*len(page.GetRows())+3*len(page.GetTotals()) > most || len(page.GetTotals()) == 0 {
				t.Errorf("a page for %d has %d rows and %d totals", most, len(page.GetRows()), len(page.GetTotals()))
			}
			if token = page.GetNextPageToken(); token == "" {
				break
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("with %d: %v, want %v", most, got, want)
		}
	}
}

// A mark is for one question. After a change of the reader's rights the list begins again.
func TestTheListsOfUsageHaveTheirOwnMarks(t *testing.T) {
	s, facts, _ := season(t)
	first, last := facts[0].day(), facts[len(facts)-1].day()
	list := func(who, project, person, last, token string) (string, error) {
		page, err := s.usageOf(who).ListProjectUsage(t.Context(), &cloudv1beta1.ListProjectUsageRequest{
			Period: &cloudv1beta1.Period{FirstDay: first, LastDay: last}, ProjectId: project, PersonId: person, PageSize: 1, PageToken: token})
		return page.GetNextPageToken(), err
	}
	mark, err := list("lead", orchard, "", last, "")
	noError(t, err)
	if mark == "" {
		t.Fatal("there is one page")
	}
	_, err = list("lead", orchard, "", last, mark)
	noError(t, err)
	for what, fn := range map[string]func() (string, error){
		"another project": func() (string, error) { return list("lead", "", "", last, mark) },
		"another person":  func() (string, error) { return list("lead", orchard, s.ids["member"], last, mark) },
		"another period":  func() (string, error) { return list("lead", orchard, "", first, mark) },
		"somebody else":   func() (string, error) { return list("admin", orchard, "", last, mark) },
	} {
		_, err := fn()
		wantCode(t, what, err, cloud.ListChanged)
	}
	s.unlink("admin_of", "lead", orchard)
	s.link("admin_of", "lead", orchard)
	_, err = list("lead", orchard, "", last, mark)
	wantCode(t, "after another appointment", err, cloud.ListChanged)
}
