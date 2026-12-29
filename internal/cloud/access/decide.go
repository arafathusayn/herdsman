package access

import (
	"maps"
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// Attr is a fact that is known or not. What is not known never allows anything.
type Attr[T any] struct {
	value T
	known bool
}

// Known is a fact.
func Known[T any](v T) Attr[T] { return Attr[T]{v, true} }

// Item names one thing at a task tool, so that leave for one is never leave for another.
type Item struct {
	Tool, Workspace string
	// Project and List are the ends of the link that brings the list here, and Generation
	// is that link's.
	Project, List string
	Generation    int64
	// Kind is Task or Comment, and ID is the tool's own. Version names an older text of it,
	// and is empty for the present one.
	Kind    Type
	ID      string
	Version string
}

// Resource is the thing that is asked for. Which facts must be known depends on its type;
// rights.txt says so.
//
// The answer is only as good as these facts. All of them come from rows that the store
// read in the transaction of the request, and none from the request itself, apart from the
// ID that was looked up. The functions in graph.go build them that way. A Resource that
// is put together by hand is for things that the graph does not have.
type Resource struct {
	Type Type
	ID   string
	// Owner is the person that it is about, or who made it. A known "" is nobody.
	Owner Attr[string]
	// Projects are those that it is in. Known and empty means none.
	Projects Attr[[]string]
	// Time is when it came into being, in milliseconds since 1970. For usage it is the start
	// of the work, so that a record lies completely in a term that began before it.
	Time Attr[int64]
	// Link is the exact link that the thing is, or is about. Generation 0 says that there is
	// none now, for one that is to be made.
	Link Attr[ontology.Link]
	// Item is what the task tool has to give to the person's own key: the task, the
	// comment, or that very version of a text.
	Item Attr[Item]
}

// own is a copy that shares nothing which somebody else can change.
func (r Resource) own() Resource {
	r.Projects.value = slices.Clone(r.Projects.value)
	return r
}

// same says whether every fact is the same.
func (r Resource) same(o Resource) bool {
	return r.Type == o.Type && r.ID == o.ID && r.Owner == o.Owner && r.Time == o.Time && r.Link == o.Link && r.Item == o.Item &&
		r.Projects.known == o.Projects.known && slices.Equal(r.Projects.value, o.Projects.value)
}

// subject is who asks. Only subjectOf makes one, from the store. The zero value is nobody.
type subject struct {
	id      string
	removed bool
	// ended says that the sign-in behind the request was ended.
	ended         bool
	platformAdmin bool
	// admin has the projects that the person runs, and member those that they are a
	// member of, with the time since when.
	admin, member map[string]int64
	// connections has the person's accounts at task tools, with the generation of each
	// link. A new key for the same account is a new generation.
	connections map[string]int64
	// links are all of the above as the store has them, in a fixed order.
	links []ontology.Link
}

// Given is what a task tool has just given to a person's own key, for one answer. Account
// and Generation name the connection of that key, and Items what the tool gave.
type Given struct {
	Account    string
	Generation int64
	Items      map[Item]bool
}

// moment is what a question depends on beside who, what and which thing.
type moment struct {
	ch Channel
	// isLast says whether a person is the only Platform Admin.
	isLast func(person string) (bool, error)
	given  []Given
}

// isGiven says whether a tool gave an item to a key that the person has now.
func (s subject) isGiven(item Item, all []Given) bool {
	return item.ID != "" && slices.ContainsFunc(all, func(g Given) bool {
		generation, held := s.connections[g.Account]
		return held && generation == g.Generation && g.Items[item]
	})
}

// Decision is an answer and the rule that gave it. The rule is for the audit and for
// Platform Admins; the person who was refused gets ErrDenied, which says nothing.
type Decision struct {
	Allow bool
	Rule  string
}

func refuse(rule string) Decision { return Decision{Rule: rule} }

// refusal says why nobody, or not this person, or not over this channel, may do it,
// whatever the thing is.
func (p *Policy) refusal(s subject, a Action, ch Channel) string {
	r := p.row(a)
	switch {
	case s.id == "":
		return "not signed in"
	case s.removed:
		return "removed"
	case s.ended:
		return "the sign-in was ended"
	case r == nil:
		return "unknown action"
	}
	for _, f := range p.forbids {
		if f.when == always && slices.Contains(f.actions, a) {
			return f.name
		}
	}
	if !slices.Contains(r.channels, ch) {
		return "not over this channel"
	}
	return ""
}

// lacks names what a thing would have to be or have, and is not or has not. One question
// and a filter both ask it.
func lacks(on Type, needs []Fact, res Resource) string {
	if res.Type != on {
		return "not a " + string(on)
	}
	for _, fact := range needs {
		has := false
		switch fact {
		case FactOwner:
			has = res.Owner.known
		case FactProjects:
			has = res.Projects.known
		case FactTime:
			has = res.Time.known
		case FactLink:
			has = res.Link.known
		case FactItem:
			has = res.Item.known
		}
		if !has {
			return "its " + string(fact) + " is not known"
		}
	}
	return ""
}

// decide answers one question.
func (p *Policy) decide(s subject, a Action, res Resource, m moment) Decision {
	if rule := p.refusal(s, a, m.ch); rule != "" {
		return refuse(rule)
	}
	r := p.row(a)
	if rule := lacks(r.on, p.needs[r.on], res); rule != "" {
		return refuse(rule)
	}
	for _, f := range p.forbids {
		if f.when != lastPlatformAdmin || !slices.Contains(f.actions, a) {
			continue
		}
		last, err := m.isLast(res.Owner.value)
		if err != nil {
			return refuse("the platform admins could not be read")
		}
		if last {
			return refuse(f.name)
		}
	}
	if s.platformAdmin && r.platformAdmin == yes {
		return Decision{true, "platform admin"}
	}
	if s.id == res.Owner.value && r.owner == yes {
		return Decision{true, "own data"}
	}
	rule := "no rule allows it"
	for _, project := range res.Projects.value {
		since, runs := s.admin[project]
		_, member := s.member[project]
		for _, cell := range []struct {
			name, answer string
			holds        bool
		}{
			{"own data", r.owner, s.id == res.Owner.value && (runs || member)},
			{"project admin", r.projectAdmin, runs},
			{"project member", r.projectMember, member},
		} {
			if !cell.holds {
				continue
			}
			switch cell.answer {
			case yes:
				return Decision{true, cell.name}
			case sinceRole:
				if res.Time.value >= firstAfter(since) {
					return Decision{true, cell.name}
				}
				rule = "older than the role"
			case withOwnAccess:
				if s.isGiven(res.Item.value, m.given) {
					return Decision{true, cell.name}
				}
				rule = "no own access to the item"
			}
		}
	}
	return refuse(rule)
}

// Terms are the conditions for the rows of a list or a total. The store puts them into its
// query, before it counts, sorts or cuts into pages. A row passes when it is of the Type
// and has all that it Needs, and then All holds, or Owner, or Projects together with
// Items. A row where one of the needed facts is missing passes never, not even for All:
// in a query, that is IS NOT NULL for each of them.
type Terms struct {
	Type  Type
	Needs []Fact
	// All lets every row through.
	All bool
	// Owner lets the rows of this person through, when it is not empty.
	Owner string
	// Projects lets the rows of a project through that are not older than the time.
	Projects map[string]int64
	// OnlyItems asks a row of a project to be one of Items too, which are those that the
	// task tools have just given to the person's own keys.
	OnlyItems bool
	Items     map[Item]bool
}

// own is a copy that shares nothing which somebody else can change.
func (t Terms) own() Terms {
	t.Needs, t.Projects, t.Items = slices.Clone(t.Needs), maps.Clone(t.Projects), maps.Clone(t.Items)
	return t
}

func (t Terms) equal(o Terms) bool {
	return t.Type == o.Type && slices.Equal(t.Needs, o.Needs) && t.All == o.All && t.Owner == o.Owner && maps.Equal(t.Projects, o.Projects) &&
		t.OnlyItems == o.OnlyItems && maps.Equal(t.Items, o.Items)
}

// nowhere says that no row can pass, whatever a task tool gives. nothing says that none
// can pass now.
func (t Terms) nowhere() bool { return !t.All && t.Owner == "" && len(t.Projects) == 0 }

func (t Terms) nothing() bool {
	return t.nowhere() || !t.All && t.Owner == "" && t.OnlyItems && len(t.Items) == 0
}

// firstAfter is the first time that counts as after a role began. Work of that very
// millisecond can be from before it.
func firstAfter(since int64) int64 { return since + 1 }

// anyTime is older than every row.
const anyTime = -1 << 63

// terms is decide for all rows at once. Only reading has it.
func (p *Policy) terms(s subject, a Action, m moment) Terms {
	r := p.row(a)
	if p.refusal(s, a, m.ch) != "" || r.kind != reads {
		return Terms{}
	}
	if s.platformAdmin && r.platformAdmin == yes {
		return Terms{Type: r.on, Needs: p.needs[r.on], All: true}
	}
	t := Terms{Type: r.on, Needs: p.needs[r.on], Projects: map[string]int64{}, OnlyItems: asksTool(*r), Items: map[Item]bool{}}
	if r.owner == yes {
		t.Owner = s.id
	}
	if r.projectMember != no {
		for project := range s.member {
			t.Projects[project] = anyTime
		}
	}
	for project, since := range s.admin {
		switch r.projectAdmin {
		case yes, withOwnAccess:
			t.Projects[project] = anyTime
		case sinceRole:
			t.Projects[project] = firstAfter(since)
		}
	}
	if t.OnlyItems {
		for _, g := range m.given {
			for item := range g.Items {
				if s.isGiven(item, m.given) {
					t.Items[item] = true
				}
			}
		}
	}
	return t
}

// Matches says whether a row passes. A store that cannot ask its database this way uses it.
func (t Terms) Matches(res Resource) bool {
	if lacks(t.Type, t.Needs, res) != "" {
		return false
	}
	if t.All || t.Owner != "" && t.Owner == res.Owner.value {
		return true
	}
	return (!t.OnlyItems || t.Items[res.Item.value]) && slices.ContainsFunc(res.Projects.value, func(project string) bool {
		since, ok := t.Projects[project]
		return ok && res.Time.value >= since
	})
}
