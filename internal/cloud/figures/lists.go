package figures

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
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
	err = f.desk.Read(ctx, who, func(r request) error {
		after, err := f.pages.From(r.Guard, access.UsageRead, q, page.Mark)
		if err != nil {
			return err
		}
		counts := counted[usage.Everybody]{ask: func(may usage.Filter) (usage.Everybody, error) {
			return usage.NewReports(r.View.Usage()).Ask(ctx, usage.Question{May: may, In: in, Person: about.Person})
		}}
		read, _, err := counts.open(r, access.UsageRead)
		if err != nil {
			return err
		}
		sums, may, err := counts.total(r)
		if err != nil {
			return err
		}
		out = PeoplePage{}
		if may.All {
			out.Total = sums.Tokens
		}
		i, there := slices.BinarySearchFunc(read.People, after, func(p usage.PersonUse, id string) int { return cmp.Compare(p.Person, id) })
		if there {
			i++
		}
		rows := read.People[i:]
		n, err := fit(len(rows), size, f.Measure.Most-f.Measure.Uses(out.Total), func(i int) int { return f.Measure.Person(rows[i]) })
		if err != nil {
			return err
		}
		if out.People = rows[:n]; n < len(rows) {
			out.Next, err = f.pages.Mark(r.Guard, access.UsageRead, q, rows[n-1].Person)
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

// Work is what one person used in one project.
type Work struct {
	Project string
	usage.MemberUse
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
	Rows   []Work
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
	err = f.desk.Read(ctx, who, func(r request) error {
		after, err := f.pages.From(r.Guard, access.UsageRead, q, page.Mark)
		if err != nil {
			return err
		}
		counts := counted[[]usage.ProjectUse]{ask: func(may usage.Filter) ([]usage.ProjectUse, error) {
			return f.Rules().On(r.View.Usage()).Ask(ctx, about.Project, usage.Question{May: may, In: in, Person: about.Person})
		}}
		read, _, err := counts.open(r, access.UsageRead)
		if err != nil {
			return err
		}
		sums, may, err := counts.total(r)
		if err != nil {
			return err
		}
		out, err = f.workPage(read, totalsOf(sums, may), after, size)
		if err != nil || out.Next == "" {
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

// totalsOf gives the sum of each project that the filter lets through as a whole. The sum
// of one in which nothing was done since the appointment is there too, and is empty.
func totalsOf(sums []usage.ProjectUse, may usage.Filter) map[string]ProjectTotal {
	out := map[string]ProjectTotal{}
	for _, one := range sums {
		if since, admin := may.Projects[one.Project]; may.All || admin {
			if may.All {
				since = time.Time{}
			}
			out[one.Project] = ProjectTotal{Project: one.Project, Tokens: one.Tokens, Since: since}
		}
	}
	return out
}

// workPage cuts a page out of the rows. Its Next is the place of the last row, and "" when
// that is the last of all.
func (f *Figures) workPage(read []usage.ProjectUse, totals map[string]ProjectTotal, after string, size int) (out WorkPage, err error) {
	project, person, _ := strings.Cut(after, "/")
	var rows []Work
	for _, p := range read {
		for _, one := range p.People {
			if cmp.Or(cmp.Compare(p.Project, project), cmp.Compare(one.Person, person)) > 0 {
				rows = append(rows, Work{p.Project, one})
			}
		}
	}
	first := func(i int) bool { return i == 0 || rows[i-1].Project != rows[i].Project }
	n, err := fit(len(rows), size, f.Measure.Most, func(i int) int {
		bytes := f.Measure.Work(rows[i])
		if total, seen := totals[rows[i].Project]; seen && first(i) {
			bytes += f.Measure.Total(total)
		}
		return bytes
	})
	if err != nil {
		return WorkPage{}, err
	}
	out.Rows = rows[:n]
	for i, row := range out.Rows {
		if total, seen := totals[row.Project]; seen && first(i) {
			out.Totals = append(out.Totals, total)
		}
	}
	if n < len(rows) {
		out.Next = rows[n-1].Project + "/" + rows[n-1].Person
	}
	return out, nil
}
