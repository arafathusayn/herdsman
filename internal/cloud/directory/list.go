package directory

import (
	"context"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

const (
	usualPage = 100
	mostPage  = 500
)

// Listed is a person in a list. PlatformAdmin is nil for a reader who may not know it.
type Listed struct {
	people.Person
	PlatformAdmin *bool
}

// Page is a part of a list. Next is empty at its end.
type Page struct {
	People []Listed
	Next   string
}

// question is the same for every page, because this list has no filter.
var question = access.Question{Method: "PeopleService/ListPeople"}

// List gives the people whom somebody may see, by their id. After is the Next of the page
// before.
func (d *Directory) List(ctx context.Context, who people.Subject, size int, after string) (Page, error) {
	switch {
	case size < 0:
		return Page{}, FieldError{Field: "page_size"}
	case size == 0:
		size = usualPage
	}
	size = min(size, mostPage)
	var out Page
	err := d.desk.Read(ctx, who, func(r request) (err error) { out, err = d.page(r, size, after); return err })
	if err != nil {
		return Page{}, err
	}
	return out, nil
}

func (d *Directory) page(r request, size int, after string) (Page, error) {
	from := ""
	if after != "" {
		var err error
		if from, err = d.cursors.Place(r.Guard, access.PersonRead, question, after); err != nil {
			return Page{}, ErrListChanged
		}
	}
	// One more than fits says whether there is another page.
	rows, err := r.View.People(r.Filter(access.PersonRead).Terms(), from, size+1)
	if err != nil {
		return Page{}, err
	}
	more := len(rows) > size
	rows = rows[:min(size, len(rows))]
	found, err := access.OpenAll(r.Guard, access.PersonRead, rows)
	if err != nil {
		return Page{}, err
	}
	if len(found) != len(rows) {
		return Page{}, access.ErrUnavailable // The query and the rights do not agree.
	}
	out := Page{}
	if out.People, err = listed(r, found); err != nil || !more {
		return out, err
	}
	out.Next, err = d.cursors.Mark(r.Guard, access.PersonRead, question, found[len(found)-1].ID)
	return out, err
}

// listed adds the role of each person whose rights the reader may read.
func listed(r request, found []people.Person) ([]Listed, error) {
	sealed := make([]access.Sealed[Role], len(found))
	for i, p := range found {
		var err error
		if sealed[i], err = r.View.Role(p.ID); err != nil {
			return nil, err
		}
	}
	roles, err := access.OpenAll(r.Guard, access.RightsRead, sealed)
	if err != nil {
		return nil, err
	}
	admin := make(map[string]*bool, len(roles))
	for _, role := range roles {
		admin[role.Person] = &role.PlatformAdmin
	}
	out := make([]Listed, len(found))
	for i, p := range found {
		out[i] = Listed{p, admin[p.ID]}
	}
	return out, nil
}
