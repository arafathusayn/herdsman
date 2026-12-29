package web

import (
	"context"
	"net/http"
	"net/url"

	"github.com/arafathusayn/herdsman/internal/cloud/decision"
	"github.com/arafathusayn/herdsman/internal/cloud/guard"
	"github.com/arafathusayn/herdsman/internal/cloud/people"
)

const (
	peoplePath, personPath, askPerson = "/people", "/people/person", "/people/confirm"
	peopleNav                         = "people"
)

// personRow is a person on a page. Admin is empty for a reader who may not know it.
type personRow struct {
	ID, Email, Href string
	Removed, Admin  bool
	Known           bool // whether Admin is told
	You             bool
}

func (p personRow) Name() string { return shown(p.Email, p.ID) }

func personHref(id string) string { return personPath + "?" + url.Values{"person": {id}}.Encode() }

// personOrder is a change of a person, with what they have to be for it to make sense.
type personOrder struct {
	word         string // in the address
	action       string
	title, text  string
	ofSelf       string
	button, done string
	danger       bool
	fits         func(personRow) bool
	do           func(People) func(ctx context.Context, who people.Subject, operation, person string) error
}

// The texts say what the help of herdsman cloud people says.
var personOrders = []personOrder{
	{
		word: "end-access", action: "person.end_access", title: "End access", button: "End every sign-in", danger: true,
		text: "Ends every sign-in that the person has now, on all computers and in all browsers. They are not locked out: they can sign in again at once. Their usage reports stop only until Google gives their computer a newer token.",
		done: "the order to end every sign-in of this person.",
		fits: func(p personRow) bool { return !p.Removed },
		do:   func(p People) func(context.Context, people.Subject, string, string) error { return p.EndAccess },
	},
	{
		word: "remove", action: "person.remove", title: "Remove", button: "Remove this person", danger: true,
		text:   "Ends every sign-in, and the person cannot sign in again until an admin takes them back. They are taken out of all projects and lose every admin role. Taking them back does not bring these back. Their usage reports stop. Their name and records stay.",
		ofSelf: "This is you. You are signed out and cannot sign in again until another admin takes you back.",
		done:   "the order to remove this person.",
		fits:   func(p personRow) bool { return !p.Removed },
		do:     func(p People) func(context.Context, people.Subject, string, string) error { return p.Remove },
	},
	{
		word: "take-back", action: "person.restore", title: "Take back", button: "Take this person back",
		text: "Lets the removed person sign in again. Their projects and admin roles have to be given again. What was purged does not come back.",
		done: "that this person may sign in again. Taking them back gave them no project and no admin role, and nothing that was purged.",
		fits: func(p personRow) bool { return p.Removed },
		do:   func(p People) func(context.Context, people.Subject, string, string) error { return p.TakeBack },
	},
	{
		word: "make-admin", action: "platform_admin.grant", title: "Make an admin of the Cloud", button: "Make this person an admin",
		text: "An admin of the Cloud sees everybody and their usage, and may change people, projects and other admins.",
		done: "the order to grant the Cloud admin role to this person.",
		fits: func(p personRow) bool { return !p.Removed && p.Known && !p.Admin },
		do:   func(p People) func(context.Context, people.Subject, string, string) error { return p.Grant },
	},
	{
		word: "dismiss-admin", action: "platform_admin.revoke", title: "Dismiss as an admin of the Cloud", button: "Dismiss this admin", danger: true,
		text:   "Takes the admin role away. They keep their sign-ins and their projects.",
		ofSelf: "This is you. Only another admin can make you one again.",
		done:   "the order to revoke the Cloud admin role of this person.",
		fits:   func(p personRow) bool { return !p.Removed && p.Admin },
		do:     func(p People) func(context.Context, people.Subject, string, string) error { return p.Revoke },
	},
}

func (o Options) peoplePages() []guard.Route {
	out := []guard.Route{
		o.page(peoplePath, o.people, "person.read", "rights.read"),
		o.page(personPath, o.person, "person.read", "rights.read"),
		o.page(askPerson, o.askPerson, "person.read", "rights.read"),
	}
	for _, order := range personOrders {
		do := order.do(o.People)
		out = append(out, o.change(change{
			path: peoplePath + "/" + order.word, action: order.action, fields: []string{"person"}, done: order.done, at: peopleNav,
			do: func(ctx context.Context, who people.Subject, operation string, f map[string]string) error {
				return do(ctx, who, operation, f["person"])
			},
			back: func(f map[string]string) link { return link{personHref(f["person"]), "Back to the person"} },
		}))
	}
	return out
}

func (o Options) people(r *http.Request, who people.Subject) (view, error) {
	after := asking(r, "after")
	found, err := o.People.List(r.Context(), who, rows, after)
	about := struct {
		People []personRow
		Later  bool
		Next   string
	}{Later: after != ""}
	for _, p := range found.People {
		about.People = append(about.People, rowOf(p.Person, p.PlatformAdmin, who))
	}
	if found.Next != "" {
		about.Next = peoplePath + "?" + url.Values{"after": {found.Next}}.Encode()
	}
	return view{"people", about}, err
}

func rowOf(p people.Person, admin *bool, who people.Subject) personRow {
	return personRow{ID: p.ID, Email: p.Email, Href: personHref(p.ID), Removed: p.State != people.Active,
		Admin: admin != nil && *admin, Known: admin != nil, You: p.ID == who.Person()}
}

func (o Options) onePerson(r *http.Request, who people.Subject) (personRow, map[string]bool, error) {
	found, err := o.People.One(r.Context(), who, asking(r, "person"))
	if err != nil {
		return personRow{}, nil, err
	}
	may, err := o.People.May(r.Context(), who, found.ID)
	return rowOf(found.Person, found.PlatformAdmin, who), may, err
}

// offer is a change that somebody could make, with the page that asks for it.
type offer struct {
	Title, Text, Href string
	Danger            bool
}

func (o Options) person(r *http.Request, who people.Subject) (view, error) {
	p, may, err := o.onePerson(r, who)
	about := struct {
		personRow
		Offers []offer
		Usage  string
	}{personRow: p, Usage: usagePath + "/people?" + url.Values{"person": {p.ID}}.Encode()}
	for _, order := range personOrders {
		if may[order.action] && order.fits(p) {
			about.Offers = append(about.Offers, offer{order.title, order.text, askPerson + "?" + url.Values{"person": {p.ID}, "do": {order.word}}.Encode(), order.danger})
		}
	}
	return view{"person", about}, err
}

// askPerson names the person, so that nobody changes another one by mistake.
func (o Options) askPerson(r *http.Request, who people.Subject) (view, error) {
	p, may, err := o.onePerson(r, who)
	if err != nil {
		return view{}, err
	}
	word := asking(r, "do")
	for _, order := range personOrders {
		if order.word != word || !may[order.action] || !order.fits(p) {
			continue
		}
		about := asked{At: peopleNav, Title: order.title, Thing: p.Name(), ID: p.ID, Text: []string{order.text}, Action: peoplePath + "/" + order.word, Button: order.button, Danger: order.danger,
			Operation: newOrder(who), Fields: []field{{"person", p.ID}}, Back: link{p.Href, "Cancel"}}
		if p.You && order.ofSelf != "" {
			about.Text = append(about.Text, order.ofSelf)
		}
		return view{"confirm", about}, nil
	}
	return view{}, decision.ErrDenied
}
