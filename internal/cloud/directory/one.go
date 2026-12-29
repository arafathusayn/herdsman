package directory

import (
	"context"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

// One gives one person, as List does.
func (d *Directory) One(ctx context.Context, who people.Subject, person string) (Listed, error) {
	if !isPerson(person) {
		return Listed{}, FieldError{Field: "person_id"}
	}
	var out Listed
	err := d.desk.Read(ctx, who, func(r request) error {
		found, err := personOf(r, person)
		if err != nil {
			return err
		}
		if found.ID != person { // The rights can say yes about nobody.
			return decision.ErrDenied
		}
		all, err := listed(r, []people.Person{found})
		if err == nil {
			out = all[0]
		}
		return err
	})
	if err != nil {
		return Listed{}, err
	}
	return out, nil
}

func isPerson(id string) bool { return decision.IsID(id, "person") }

// Find gives those with this email who may come in here and whom the caller may see. Only the
// letters of ASCII have two cases.
func (d *Directory) Find(ctx context.Context, who people.Subject, email string) ([]people.Person, error) {
	if email == "" {
		return nil, FieldError{Field: "email"}
	}
	var out []people.Person
	err := d.desk.Read(ctx, who, func(r request) error {
		out = nil
		terms := r.Filter(access.PersonRead).Terms()
		for after := ""; ; {
			rows, err := r.View.People(terms, after, mostPage)
			if err != nil {
				return err
			}
			found, err := access.OpenAll(r.Guard, access.PersonRead, rows)
			if err != nil {
				return err
			}
			if len(found) != len(rows) {
				return access.ErrUnavailable // The query and the rights do not agree.
			}
			for _, p := range found {
				if p.State == people.Active && len(p.Email) == len(email) && strings.EqualFold(p.Email, email) {
					out = append(out, p)
				}
			}
			if len(rows) < mostPage {
				return nil
			}
			after = found[len(found)-1].ID
		}
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Emails gives the addresses of these people, as far as the caller may read them.
func (d *Directory) Emails(ctx context.Context, who people.Subject, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	err := d.desk.Read(ctx, who, func(r request) error {
		clear(out)
		_ = r.Filter(access.PersonRead) // In the audit this is one list.
		sealed := make([]access.Sealed[people.Person], len(ids))
		for i, id := range ids {
			if !isPerson(id) {
				return FieldError{Field: "person_id"}
			}
			p, _, err := r.View.Person(id)
			if err != nil {
				return err
			}
			res, err := access.PersonResource(r.View, id)
			if err != nil {
				return err
			}
			sealed[i] = access.Seal(p, res)
		}
		found, err := access.OpenAll(r.Guard, access.PersonRead, sealed)
		for _, p := range found {
			out[p.ID] = p.Email
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// abouts has what the rights are asked about for each change of a person.
var abouts = map[access.Action]about{
	access.PersonEndAccess: access.PersonResource, access.PersonRemove: access.PersonResource,
	access.PersonRestore: access.PersonResource, access.PersonPurge: access.PersonResource,
	access.PlatformAdminGrant: access.RightsResource, access.PlatformAdminRevoke: access.RightsResource,
}

// May says which changes of a person the caller could make now, by the names that they have in
// the table of rights. See decision.Desk.Would.
func (d *Directory) May(ctx context.Context, who people.Subject, person string) (map[string]bool, error) {
	if !isPerson(person) {
		return nil, FieldError{Field: "person_id"}
	}
	var asks []decision.Ask[View]
	for action, of := range abouts {
		asks = append(asks, decision.Ask[View]{Action: action, About: func(v View) (access.Resource, error) { return of(v, person) }})
	}
	yes, err := d.desk.Would(ctx, who, asks)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for i, ask := range asks {
		out[string(ask.Action)] = yes[i]
	}
	return out, nil
}
