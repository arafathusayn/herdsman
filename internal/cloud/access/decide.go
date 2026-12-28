package access

import (
	"maps"
	"slices"
)

// Attr is a fact that is known or not. What is not known never allows anything.
type Attr[T any] struct {
	value T
	known bool
}

// Known is a fact.
func Known[T any](v T) Attr[T] { return Attr[T]{v, true} }

// Resource is the thing that is asked for. Which attributes it must have depends on its
// type; rights.txt says so.
type Resource struct {
	Type Type
	ID   string
	// Owner is the person that it is about, or who made it. A known "" is nobody.
	Owner Attr[string]
	// Projects are those that it is in. Known and empty means none.
	Projects Attr[[]string]
	// Time is when it came into being, in seconds. For usage it is the start of the work, so
	// that a record lies completely in a term that has begun before.
	Time Attr[int64]
	// Item is what the task tool has to give to the person's own key: the task, the
	// comment, or that very version of a text.
	Item Attr[string]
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
	// connections has the person's accounts at task tools, and since when each is
	// connected. A new key for the same account is a new connection.
	connections map[string]int64
}

// Given is what a task tool has just given to a person's own key, for one answer. Account
// and Connected name the connection of that key, and Items what the tool gave.
type Given struct {
	Account   string
	Connected int64
	Items     map[string]bool
}

// moment is what a question depends on beside who, what and which thing.
type moment struct {
	ch Channel
	// isLast says whether a person is the only Platform Admin.
	isLast func(person string) (bool, error)
	given  []Given
}

// isGiven says whether a tool gave an item to a key that the person has now.
func (s subject) isGiven(item string, all []Given) bool {
	return slices.ContainsFunc(all, func(g Given) bool {
		connected, held := s.connections[g.Account]
		return held && connected == g.Connected && g.Items[item]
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

// lacks names what the thing would have to have for the action, and has not.
func (p *Policy) lacks(r *row, res Resource) string {
	if res.Type != r.on {
		return "not a " + string(r.on)
	}
	has := map[string]bool{attrOwner: res.Owner.known, attrProjects: res.Projects.known, attrTime: res.Time.known, attrItem: res.Item.known}
	for _, attr := range p.needs[r.on] {
		if !has[attr] {
			return "its " + attr + " is not known"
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
	if rule := p.lacks(r, res); rule != "" {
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
				if res.Time.value >= since {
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
// query, before it counts, sorts or cuts into pages. A row passes when All holds, or
// Owner, or Projects together with Items.
type Terms struct {
	// All lets every row through.
	All bool
	// Owner lets the rows of this person through, when it is not empty.
	Owner string
	// Projects lets the rows of a project through that are not older than the time.
	Projects map[string]int64
	// OnlyItems asks a row of a project to be one of Items too, which are those that the
	// task tools have just given to the person's own keys.
	OnlyItems bool
	Items     map[string]bool
}

func (t Terms) equal(o Terms) bool {
	return t.All == o.All && t.Owner == o.Owner && maps.Equal(t.Projects, o.Projects) &&
		t.OnlyItems == o.OnlyItems && maps.Equal(t.Items, o.Items)
}

// nowhere says that no row can pass, whatever a task tool gives. nothing says that none
// can pass now.
func (t Terms) nowhere() bool { return !t.All && t.Owner == "" && len(t.Projects) == 0 }

func (t Terms) nothing() bool {
	return t.nowhere() || !t.All && t.Owner == "" && t.OnlyItems && len(t.Items) == 0
}

// anyTime is older than every row.
const anyTime = -1 << 63

// terms is decide for all rows at once. Only reading has it.
func (p *Policy) terms(s subject, a Action, m moment) Terms {
	r := p.row(a)
	if p.refusal(s, a, m.ch) != "" || r.kind != reads {
		return Terms{}
	}
	if s.platformAdmin && r.platformAdmin == yes {
		return Terms{All: true}
	}
	t := Terms{Projects: map[string]int64{}, OnlyItems: asksTool(*r), Items: map[string]bool{}}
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
			t.Projects[project] = since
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
	if t.All || t.Owner != "" && t.Owner == res.Owner.value {
		return true
	}
	return (!t.OnlyItems || t.Items[res.Item.value]) && slices.ContainsFunc(res.Projects.value, func(project string) bool {
		since, ok := t.Projects[project]
		return ok && res.Time.value >= since
	})
}
