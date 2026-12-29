package rpc

import (
	"context"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
	cloudv1beta1 "github.com/arafathusayn/herdsman/sdk/cloud/v1beta1"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// Figures answers for usage. *figures.Figures does.
type Figures interface {
	People(ctx context.Context, who people.Subject, about figures.AboutPeople, page figures.Page) (figures.PeoplePage, error)
	Work(ctx context.Context, who people.Subject, about figures.AboutWork, page figures.Page) (figures.WorkPage, error)
	Send(ctx context.Context, who people.Subject, records []usage.Record) ([]usage.Verdict, error)
}

// Measure is how much an answer about usage can have: 4 MiB, less what is around its parts.
// JSON is the larger one of the two forms in which it can go out.
func Measure() figures.Measure {
	return figures.Measure{
		Most:   4<<20 - 64<<10,
		Person: func(p usage.PersonUse) int { return bytesOf(personUsageOf(p)) },
		Work:   func(w usage.MemberUse) int { return bytesOf(workOf(w)) },
		Total:  func(t figures.ProjectTotal) int { return bytesOf(totalOf(t)) },
		Uses:   func(u []usage.Use) int { return bytesOf(&cloudv1beta1.ListPeopleUsageResponse{Total: usesOf(u)}) },
	}
}

func bytesOf(m proto.Message) int {
	raw, err := protojson.Marshal(m)
	if err != nil {
		return 4 << 20 // It can go out in no answer.
	}
	return len(raw) + len(", ")
}

func usageCalls(o Options) []guard.Route {
	const service = cloudv1beta1.UsageServiceName
	return []guard.Route{
		serve(o, service, "ListPeopleUsage", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListPeopleUsageRequest) (*cloudv1beta1.ListPeopleUsageResponse, error) {
			got, err := o.Figures.People(ctx, who, figures.AboutPeople{Days: daysOf(req.GetPeriod()), Person: req.GetPersonId()}, pageOf(req))
			return &cloudv1beta1.ListPeopleUsageResponse{People: each(got.People, personUsageOf), Total: usesOf(got.Total), NextPageToken: got.Next}, err
		}),
		serve(o, service, "ListProjectUsage", func(ctx context.Context, who people.Subject, req *cloudv1beta1.ListProjectUsageRequest) (*cloudv1beta1.ListProjectUsageResponse, error) {
			about := figures.AboutWork{Days: daysOf(req.GetPeriod()), Project: req.GetProjectId(), Person: req.GetPersonId()}
			got, err := o.Figures.Work(ctx, who, about, pageOf(req))
			return &cloudv1beta1.ListProjectUsageResponse{Rows: each(got.Rows, workOf), Totals: each(got.Totals, totalOf), NextPageToken: got.Next}, err
		}),
		serve(o, service, "SendProjectRecords", func(ctx context.Context, who people.Subject, req *cloudv1beta1.SendProjectRecordsRequest) (*cloudv1beta1.SendProjectRecordsResponse, error) {
			got, err := o.Figures.Send(ctx, who, each(req.GetRecords(), recordOf))
			return &cloudv1beta1.SendProjectRecordsResponse{Verdicts: each(got, verdictOf)}, err
		}),
	}
}

func daysOf(p *cloudv1beta1.Period) figures.Days {
	return figures.Days{First: p.GetFirstDay(), Last: p.GetLastDay()}
}

func pageOf(req interface {
	GetPageSize() int32
	GetPageToken() string
}) figures.Page {
	return figures.Page{Size: int(req.GetPageSize()), Mark: req.GetPageToken()}
}

func personUsageOf(p usage.PersonUse) *cloudv1beta1.PersonUsage {
	return &cloudv1beta1.PersonUsage{
		PersonId: p.Person, Days: int32(p.Days), Uses: usesOf(p.Tokens), Limits: each(p.Limits, limitOf), SetAside: int32(p.SetAside),
	}
}

func workOf(w usage.MemberUse) *cloudv1beta1.ProjectUsage {
	return &cloudv1beta1.ProjectUsage{ProjectId: w.Project, PersonId: w.Person, Uses: usesOf(w.Tokens), SetAside: int32(w.SetAside)}
}

func totalOf(t figures.ProjectTotal) *cloudv1beta1.ProjectTotal {
	out := &cloudv1beta1.ProjectTotal{ProjectId: t.Project, Uses: usesOf(t.Tokens)}
	if !t.Since.IsZero() {
		out.SinceMs = t.Since.UnixMilli()
	}
	return out
}

// accounts has the two spellings of an account. One that is not here has no name in the
// contract, and the empty one that it gives back can never be right.
var accounts = map[cloudv1beta1.Account]usage.Account{
	cloudv1beta1.Account_ACCOUNT_COMPANY:  usage.Company,
	cloudv1beta1.Account_ACCOUNT_PERSONAL: usage.Personal,
}

func accountOf(a usage.Account) cloudv1beta1.Account {
	for out, name := range accounts {
		if name == a {
			return out
		}
	}
	return cloudv1beta1.Account_ACCOUNT_UNSPECIFIED
}

func usesOf(uses []usage.Use) []*cloudv1beta1.Use {
	return each(uses, func(u usage.Use) *cloudv1beta1.Use {
		return &cloudv1beta1.Use{Service: u.Service, Account: accountOf(u.Account), Tokens: tokenCountsOf(u.Counts), Complete: u.Complete}
	})
}

func tokenCountsOf(counts usage.Counts) *cloudv1beta1.TokenCounts {
	number := func(k usage.Kind) *int64 {
		if n, known := counts[k]; known {
			return &n
		}
		return nil
	}
	return &cloudv1beta1.TokenCounts{
		Total: number(usage.Total), Input: number(usage.Input), Output: number(usage.Output),
		CacheRead: number(usage.CacheRead), CacheWrite: number(usage.CacheWrite),
	}
}

func limitOf(r usage.Reading) *cloudv1beta1.LimitReading {
	out := &cloudv1beta1.LimitReading{
		Service: r.Service, Account: accountOf(r.Account), Limit: r.Name, WindowSeconds: int64(r.Window / time.Second),
		UsedPercent: r.Used, DoesNotApply: !r.Applies,
	}
	if !r.ResetsAt.IsZero() {
		out.ResetsAtMs = r.ResetsAt.UnixMilli()
	}
	return out
}

// recordOf reads one record. What cannot be read gives a record that can never be right, so
// it gets its own verdict and spoils no other.
func recordOf(r *cloudv1beta1.ProjectRecord) usage.Record {
	day, err := time.Parse(time.DateOnly, r.GetDay())
	sample := r.GetSample()
	took, goodTook := milliseconds(sample.GetTookMs())
	first, goodFirst := milliseconds(r.GetFirstWorkMs())
	last, goodLast := milliseconds(r.GetLastWorkMs())
	if err != nil || !goodTook || !goodFirst || !goodLast {
		return usage.Record{}
	}
	counts := usage.Counts{}
	if t := r.GetTokens(); t != nil {
		for kind, n := range map[usage.Kind]*int64{
			usage.Total: t.Total, usage.Input: t.Input, usage.Output: t.Output, usage.CacheRead: t.CacheRead, usage.CacheWrite: t.CacheWrite,
		} {
			if n != nil {
				counts[kind] = *n
			}
		}
	}
	return usage.Record{
		Series: usage.Series{
			Session: r.GetSessionId(), Service: r.GetService(), Model: r.GetModel(), Day: day, Run: r.GetRunId(),
			Project: r.GetProjectId(), Membership: r.GetMembershipGeneration(), Repository: r.GetRepositoryId(), Link: r.GetLinkGeneration(),
		},
		Account: accounts[r.GetAccount()],
		Tally:   usage.Tally{Counts: counts, Complete: r.GetComplete()},
		Sample:  usage.Sample{Clock: sample.GetClockRunId(), Server: time.UnixMilli(sample.GetServerTimeMs()).UTC(), Took: took},
		First:   first, Last: last,
	}
}

// milliseconds reads a length of time, if a Duration can hold it.
func milliseconds(n int64) (time.Duration, bool) {
	d := time.Duration(n) * time.Millisecond
	return d, d.Milliseconds() == n
}

var verdicts = map[usage.Verdict]cloudv1beta1.RecordVerdict{
	usage.Accepted:   cloudv1beta1.RecordVerdict_RECORD_VERDICT_ACCEPTED,
	usage.Unreadable: cloudv1beta1.RecordVerdict_RECORD_VERDICT_UNREADABLE,
	usage.Outside:    cloudv1beta1.RecordVerdict_RECORD_VERDICT_OUTSIDE,
	usage.Late:       cloudv1beta1.RecordVerdict_RECORD_VERDICT_LATE,
	usage.Ahead:      cloudv1beta1.RecordVerdict_RECORD_VERDICT_AHEAD,
	usage.Stale:      cloudv1beta1.RecordVerdict_RECORD_VERDICT_STALE,
}

func verdictOf(v usage.Verdict) cloudv1beta1.RecordVerdict { return verdicts[v] }
