package web

import (
	"cmp"
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/arafathusayn/herdsman/internal/cloud/figures"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
	"github.com/arafathusayn/herdsman/internal/cloud/usage"
)

const usagePath = "/usage"

// Figures answers for usage. *figures.Figures does.
type Figures interface {
	People(ctx context.Context, who people.Subject, about figures.AboutPeople, page figures.Page) (figures.PeoplePage, error)
	Work(ctx context.Context, who people.Subject, about figures.AboutWork, page figures.Page) (figures.WorkPage, error)
}

func (o Options) usagePages() []guard.Route {
	return []guard.Route{
		o.page(usagePath, o.ownUsage, "usage.read", "usage.total", "person.read", "rights.read"),
		o.page(usagePath+"/people", o.usageOfPeople, "usage.read", "usage.total", "person.read", "rights.read"),
		o.page(usagePath+"/projects", o.usageOfProjects, "usage.read", "usage.total", "person.read", "rights.read", "project.read"),
	}
}

// useRow is a sum as a page has it. A number that the AI tool does not give is empty.
type useRow struct {
	Service, Account                            string
	Total, Input, Output, CacheRead, CacheWrite string
	Partly                                      bool
}

func usesOf(uses []usage.Use) []useRow {
	out := make([]useRow, len(uses))
	for i, u := range uses {
		number := func(k usage.Kind) string {
			n, known := u.Counts[k]
			if !known {
				return ""
			}
			return grouped(n)
		}
		out[i] = useRow{u.Service, map[usage.Account]string{usage.Company: "company", usage.Personal: "personal"}[u.Account],
			number(usage.Total), number(usage.Input), number(usage.Output), number(usage.CacheRead), number(usage.CacheWrite), !u.Complete}
	}
	return out
}

// grouped writes a number with a space that does not break between its thousands.
func grouped(n int64) string {
	text := strconv.FormatInt(n, 10)
	for at := len(text) - 3; at > 0; at -= 3 {
		text = text[:at] + "\u202f" + text[at:]
	}
	return text
}

type limitRow struct{ Service, Account, Name, Window, Used, Resets string }

func limitsOf(all []usage.Reading) []limitRow {
	out := make([]limitRow, len(all))
	for i, l := range all {
		row := limitRow{Service: l.Service, Account: string(l.Account), Name: l.Name, Used: "not given"}
		switch {
		case !l.Applies:
			row.Used = "does not apply"
		case l.Used != nil:
			row.Used = strconv.FormatFloat(*l.Used, 'f', -1, 64) + "%"
		}
		if l.Window > 0 {
			row.Window = spanOf(l.Window)
		}
		if !l.ResetsAt.IsZero() {
			row.Resets = l.ResetsAt.UTC().Format("2006-01-02 15:04 UTC")
		}
		out[i] = row
	}
	return out
}

// spanOf writes the length of a limit in the largest unit that fits.
func spanOf(d time.Duration) string {
	for _, unit := range []struct {
		of   time.Duration
		name string
	}{{24 * time.Hour, "day"}, {time.Hour, "hour"}, {time.Minute, "minute"}} {
		if n := int64(d / unit.of); n > 0 && d%unit.of == 0 {
			if n == 1 {
				return "1 " + unit.name
			}
			return strconv.FormatInt(n, 10) + " " + unit.name + "s"
		}
	}
	return d.String()
}

// useOf is what one person used, or the sum of a project.
type useOf struct {
	Name, ID string // ID is empty when the name is the id.
	Uses     []useRow
	Limits   []limitRow
	Days     int
	SetAside int
	Since    string
}

type usageProject struct {
	Name, Href string
	Total      *useOf
	People     []useOf
}

// named gives the email of a person and the id to tell them apart, or only the id.
func named(emails map[string]string, person string) (name, id string) {
	if emails[person] == "" {
		return person, ""
	}
	return emails[person], person
}

// usagePage is each of the three pages. The form asks the same page about other days.
type usagePage struct {
	At, Path       string // which of the three it is
	First, Last    string
	Quick          []link
	Fields         []field
	About, AboutID string // whom or what the page is limited to
	Total          []useRow
	People         []useOf
	Projects       []usageProject
	Next           string
	Later, Empty   bool
	Admin          bool // The reader is an admin of the Cloud, for whom there is more than their own.
}

// began reads the days of a question. Without them it is about the last 7 days. The time comes
// from the Cloud, by the answer about who asks.
func (o Options) began(r *http.Request, who people.Subject, path string, about field) (usagePage, figures.Page, error) {
	me, err := o.People.WhoAmI(r.Context(), who)
	if err != nil {
		return usagePage{}, figures.Page{}, err
	}
	day := func(back int) string { return me.Now.UTC().AddDate(0, 0, -back).Format(time.DateOnly) }
	p := usagePage{At: path, Path: path, First: cmp.Or(asking(r, "first"), day(6)), Last: cmp.Or(asking(r, "last"), day(0)), Later: asking(r, "after") != "", Admin: me.PlatformAdmin}
	if about.Value != "" {
		p.Fields = []field{about}
	}
	for _, q := range []struct {
		text  string
		first int
	}{{"Today", 0}, {"7 days", 6}, {"30 days", 29}, {"90 days", 89}} {
		p.Quick = append(p.Quick, link{p.href(day(q.first), day(0), ""), q.text})
	}
	return p, figures.Page{Size: rows, Mark: asking(r, "after")}, nil
}

func (p usagePage) href(first, last, after string) string {
	q := url.Values{"first": {first}, "last": {last}}
	for _, f := range p.Fields {
		q.Set(f.Name, f.Value)
	}
	if after != "" {
		q.Set("after", after)
	}
	return p.Path + "?" + q.Encode()
}

// FirstPage is the same question from the start.
func (p usagePage) FirstPage() string { return p.href(p.First, p.Last, "") }

func (p usagePage) days() figures.Days { return figures.Days{First: p.First, Last: p.Last} }

func (o Options) ownUsage(r *http.Request, who people.Subject) (view, error) {
	p, page, err := o.began(r, who, usagePath, field{})
	if err != nil {
		return view{}, err
	}
	return o.reports(r, who, p, page, who.Person())
}

func (o Options) usageOfPeople(r *http.Request, who people.Subject) (view, error) {
	person := asking(r, "person")
	p, page, err := o.began(r, who, usagePath+"/people", field{"person", person})
	if err != nil {
		return view{}, err
	}
	return o.reports(r, who, p, page, person)
}

func (o Options) reports(r *http.Request, who people.Subject, p usagePage, page figures.Page, person string) (view, error) {
	got, err := o.Figures.People(r.Context(), who, figures.AboutPeople{Days: p.days(), Person: person}, page)
	if err != nil {
		return view{}, err
	}
	var ids []string
	if person != "" {
		ids = []string{person}
	}
	for _, one := range got.People {
		if one.Person != person {
			ids = append(ids, one.Person)
		}
	}
	names, err := o.People.Emails(r.Context(), who, ids)
	if err != nil {
		return view{}, err
	}
	if person != "" {
		p.About, p.AboutID = named(names, person)
	} else {
		p.Total = usesOf(got.Total)
	}
	for _, one := range got.People {
		name, id := named(names, one.Person)
		p.People = append(p.People, useOf{Name: name, ID: id, Uses: usesOf(one.Tokens), Limits: limitsOf(one.Limits), Days: one.Days, SetAside: one.SetAside})
	}
	if got.Next != "" {
		p.Next = p.href(p.First, p.Last, got.Next)
	}
	p.Empty = len(p.People) == 0
	return view{"usage", p}, nil
}

func (o Options) usageOfProjects(r *http.Request, who people.Subject) (view, error) {
	project := asking(r, "project")
	p, page, err := o.began(r, who, usagePath+"/projects", field{"project", project})
	if err != nil {
		return view{}, err
	}
	got, err := o.Figures.Work(r.Context(), who, figures.AboutWork{Days: p.days(), Project: project}, page)
	if err != nil {
		return view{}, err
	}
	var persons, ids []string
	if project != "" {
		ids = []string{project}
	}
	for i, row := range got.Rows {
		persons = append(persons, row.Person)
		if row.Project != project && (i == 0 || row.Project != got.Rows[i-1].Project) {
			ids = append(ids, row.Project)
		}
	}
	names, err := o.People.Emails(r.Context(), who, persons)
	if err != nil {
		return view{}, err
	}
	called, err := o.Projects.Names(r.Context(), who, ids)
	if err != nil {
		return view{}, err
	}
	if project != "" {
		p.About = shown(called[project], project)
	}
	for i, row := range got.Rows {
		if i == 0 || row.Project != got.Rows[i-1].Project {
			one := usageProject{Name: shown(called[row.Project], row.Project)}
			if called[row.Project] != "" {
				one.Href = projectHref(row.Project)
			}
			for _, t := range got.Totals {
				if t.Project == row.Project {
					one.Total = &useOf{Uses: usesOf(t.Tokens)}
					if !t.Since.IsZero() {
						one.Total.Since = t.Since.UTC().Format("2006-01-02 15:04 UTC")
					}
				}
			}
			p.Projects = append(p.Projects, one)
		}
		name, id := named(names, row.Person)
		last := &p.Projects[len(p.Projects)-1]
		last.People = append(last.People, useOf{Name: name, ID: id, Uses: usesOf(row.Tokens), SetAside: row.SetAside})
	}
	if got.Next != "" {
		p.Next = p.href(p.First, p.Last, got.Next)
	}
	p.Empty = len(p.Projects) == 0
	return view{"usage", p}, nil
}
