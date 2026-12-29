package figures

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

// AboutPeople is a question about people: about one, or about all with "".
type AboutPeople struct {
	Days
	Person string
}

// PeoplePage is one page of the answer, by the id of the person. Total is over all pages,
// and only somebody who may see all usage has it.
type PeoplePage struct {
	People []usage.PersonUse
	Total  []usage.Use
	Next   string
}

// question is what a mark is for. The same mark is not good for another question.
func question(method, project string, asked ...string) (access.Question, error) {
	text, err := json.Marshal(append(asked, project))
	q := access.Question{Method: "UsageService/" + method, Text: string(text)}
	if project != "" {
		q.Projects = []string{project} // A change in another project does not end the list.
	}
	return q, err
}

// People gives what people used, as their computers reported it.
func (f *Figures) People(ctx context.Context, who people.Subject, about AboutPeople, page Page) (out PeoplePage, err error) {
	in, err := about.period()
	if err != nil {
		return PeoplePage{}, err
	}
	if about.Person != "" && !decision.IsID(about.Person, "person") {
		return PeoplePage{}, decision.FieldError{Field: "person_id"}
	}
	size, err := decision.PageSize(page.Size)
	if err != nil {
		return PeoplePage{}, err
	}
	q, err := question("ListPeopleUsage", "", about.First, about.Last, about.Person)
	if err != nil {
		return PeoplePage{}, err
	}
	back, err := f.turns.take(ctx, who.Person())
	if err != nil {
		return PeoplePage{}, err
	}
	defer back()
	err = f.desk.Read(ctx, who, func(r request) error {
		after, err := f.pages.From(r.Guard, access.UsageRead, q, page.Mark)
		if err != nil {
			return err
		}
		reports, ask := usage.NewReports(r.View.Usage()), usage.Question{In: in, Person: about.Person}
		next, err := opened(r, access.UsageRead, func(may usage.Filter) func() (usage.PersonUse, bool, error) {
			ask, after := ask, after
			ask.May = may
			return func() (usage.PersonUse, bool, error) {
				one, found, err := reports.Next(ctx, ask, after)
				after = one.Person
				return one, found, err
			}
		})
		if err != nil {
			return err
		}
		total, found, err := openedTotal(r, func(may usage.Filter) func() ([]usage.Use, error) {
			ask := ask
			ask.May = may
			return func() ([]usage.Use, error) { return reports.Total(ctx, ask) }
		})
		if err != nil {
			return err
		}
		out = PeoplePage{}
		if found {
			if out.Total, err = total(); err != nil {
				return tooMuch(err)
			}
		}
		rows, more, err := fill(size, f.Measure.Most-f.Measure.Uses(out.Total), next, func(p usage.PersonUse) (int, error) { return f.Measure.Person(p), nil })
		if err != nil {
			return err
		}
		if out.People = rows; more {
			out.Next, err = f.pages.Mark(r.Guard, access.UsageRead, q, rows[len(rows)-1].Person)
		}
		return err
	})
	if err != nil {
		return PeoplePage{}, err
	}
	return out, nil
}

// AboutWork is a question about work in projects: in one project and of one person, or in
// all and of all with "".
type AboutWork struct {
	Days
	Project, Person string
}

// ProjectTotal is the sum of a project as far as the caller sees it for their role. Since is
// the start of their present term as its admin, and zero for a sum of everything.
type ProjectTotal struct {
	Project string
	Tokens  []usage.Use
	Since   time.Time
}

// WorkPage is one page of the answer, by the id of the project and then of the person. It
// has a total for each project on it that the caller may see as a whole.
type WorkPage struct {
	Rows   []usage.MemberUse
	Totals []ProjectTotal
	Next   string
}

// Work gives what people used in projects, as they recorded it.
func (f *Figures) Work(ctx context.Context, who people.Subject, about AboutWork, page Page) (out WorkPage, err error) {
	in, err := about.period()
	if err != nil {
		return WorkPage{}, err
	}
	switch {
	case about.Project != "" && !decision.IsID(about.Project, "project"):
		return WorkPage{}, decision.FieldError{Field: "project_id"}
	case about.Person != "" && !decision.IsID(about.Person, "person"):
		return WorkPage{}, decision.FieldError{Field: "person_id"}
	}
	size, err := decision.PageSize(page.Size)
	if err != nil {
		return WorkPage{}, err
	}
	q, err := question("ListProjectUsage", about.Project, about.First, about.Last, about.Person)
	if err != nil {
		return WorkPage{}, err
	}
	back, err := f.turns.take(ctx, who.Person())
	if err != nil {
		return WorkPage{}, err
	}
	defer back()
	err = f.desk.Read(ctx, who, func(r request) error {
		after, err := f.pages.From(r.Guard, access.UsageRead, q, page.Mark)
		if err != nil {
			return err
		}
		work, ask := f.Rules().On(r.View.Usage()), usage.Question{In: in, Person: about.Person}
		next, err := opened(r, access.UsageRead, func(may usage.Filter) func() (usage.MemberUse, bool, error) {
			ask, last := ask, placeOf(after)
			ask.May = may
			return func() (usage.MemberUse, bool, error) {
				one, found, err := work.Next(ctx, about.Project, ask, last)
				last = one.Place
				return one, found, err
			}
		})
		if err != nil {
			return err
		}
		total, found, err := openedTotal(r, func(may usage.Filter) func(string) (*ProjectTotal, error) {
			ask := ask
			ask.May = may
			return func(project string) (*ProjectTotal, error) { return totalOf(ctx, work, project, ask) }
		})
		if err != nil {
			return err
		}
		if !found {
			total = func(string) (*ProjectTotal, error) { return nil, nil }
		}
		if out, err = f.workPage(size, next, total); err != nil || out.Next == "" {
			return err
		}
		out.Next, err = f.pages.Mark(r.Guard, access.UsageRead, q, out.Next)
		return err
	})
	if err != nil {
		return WorkPage{}, err
	}
	return out, nil
}

// totalOf gives the sum of a project that the filter lets through as a whole, and nil for
// another one. The sum of one in which nothing was done since the appointment is there too,
// and is empty.
func totalOf(ctx context.Context, work *usage.Projects, project string, ask usage.Question) (*ProjectTotal, error) {
	since, admin := ask.May.Projects[project]
	if ask.May.All {
		since = time.Time{}
	} else if !admin {
		return nil, nil
	}
	tokens, seen, err := work.Total(ctx, project, ask)
	if err != nil || !seen {
		return nil, tooMuch(err)
	}
	return &ProjectTotal{Project: project, Tokens: tokens, Since: since}, nil
}

// workPage reads a page of rows with the total of each project on it. Its Next is the place
// of the last row, and "" when that is the last of all.
func (f *Figures) workPage(size int, next func() (usage.MemberUse, bool, error), total func(string) (*ProjectTotal, error)) (out WorkPage, err error) {
	var last string
	var sums []*ProjectTotal // one for each project so far, also for one that has none
	rows, more, err := fill(size, f.Measure.Most, next, func(one usage.MemberUse) (int, error) {
		bytes := f.Measure.Work(one)
		if one.Project == last {
			return bytes, nil
		}
		last = one.Project
		sum, err := total(one.Project)
		if sums = append(sums, sum); sum != nil {
			bytes += f.Measure.Total(*sum)
		}
		return bytes, err
	})
	if err != nil {
		return WorkPage{}, err
	}
	out.Rows = rows
	for i, row := range rows {
		if i > 0 && row.Project == rows[i-1].Project {
			continue
		}
		if sum := sums[0]; sum != nil { // That of a row that did not fit stays behind.
			out.Totals = append(out.Totals, *sum)
		}
		sums = sums[1:]
	}
	if more {
		out.Next = rows[len(rows)-1].Project + "/" + rows[len(rows)-1].Person
	}
	return out, nil
}

func placeOf(mark string) usage.Place {
	project, person, _ := strings.Cut(mark, "/")
	return usage.Place{Project: project, Person: person}
}
