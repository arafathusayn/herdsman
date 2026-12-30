package projects

import (
	"cmp"
	"maps"
	"slices"

	"github.com/arafathusayn/herdsman/internal/usage"
)

// Repository is a link of a repository to a project of which the person is a member. The
// Cloud counts the memberships and the links. Address has the Cloud's spelling.
type Repository struct {
	Project    string
	Membership int64
	ID         string
	Address    string
	Link       int64
}

func sortedList(list []Repository) []Repository {
	return slices.Compact(slices.SortedFunc(slices.Values(list), func(a, b Repository) int {
		return cmp.Or(cmp.Compare(a.Project, b.Project), cmp.Compare(a.ID, b.ID), cmp.Compare(a.Address, b.Address),
			cmp.Compare(a.Membership, b.Membership), cmp.Compare(a.Link, b.Link))
	}))
}

// Yes is what a person said yes to: one project, and the repositories in it that they were
// shown, in that membership and with those links.
type Yes struct {
	Project      string
	Repositories []Repository
	Own          []string // the services whose own use it covers
}

// Terms are all that decides what counts, besides the last look and the session itself.
type Terms struct {
	SignIn  string // names the sign-in at the Cloud; empty when there is none or it ran out
	Reports string // the same for the sign-in at the organisation
	// Rules are those of the organisation of the Cloud. They have no services while usage
	// is paused.
	usage.Rules
	// Personal has the series of the person's yes to reports about their own use, by the
	// service. It has none that does not reach the address of the Cloud.
	Personal map[string]string
	Yes      []Yes
}

func (t Terms) signedIn() bool { return t.SignIn != "" && t.Reports != "" }

// sorted gives a copy in which the order says nothing.
func (t Terms) sorted() Terms {
	names := func(list []string) []string { return slices.Compact(slices.Sorted(slices.Values(list))) }
	t.Endpoints, t.Services, t.Accounts, t.Others = names(t.Endpoints), names(t.Services), names(t.Accounts), names(t.Others)
	t.Personal = maps.Clone(t.Personal)
	t.Yes = slices.SortedFunc(slices.Values(t.Yes), func(a, b Yes) int { return cmp.Compare(a.Project, b.Project) })
	for i, y := range t.Yes {
		t.Yes[i].Repositories, t.Yes[i].Own = sortedList(y.Repositories), names(y.Own)
	}
	return t
}

func (t Terms) same(o Terms) bool {
	return t.SignIn == o.SignIn && t.Reports == o.Reports &&
		slices.Equal(t.Endpoints, o.Endpoints) && slices.Equal(t.Services, o.Services) &&
		slices.Equal(t.Accounts, o.Accounts) && slices.Equal(t.Others, o.Others) &&
		maps.Equal(t.Personal, o.Personal) &&
		slices.EqualFunc(t.Yes, o.Yes, func(a, b Yes) bool {
			return a.Project == b.Project && slices.Equal(a.Repositories, b.Repositories) && slices.Equal(a.Own, b.Own)
		})
}

// place finds the one project that the work in a folder counts for, and the yes for it.
func (t Terms) place(list []Repository, folder Checkout) (Repository, Yes, Reason) {
	none := func(why Reason) (Repository, Yes, Reason) { return Repository{}, Yes{}, why }
	origin := folder.Remotes["origin"]
	if len(origin) == 0 || slices.ContainsFunc(origin, func(address string) bool { return address == "" || address != origin[0] }) {
		return none(NotCertain)
	}
	var found []Repository
	var yes Yes
	known := false
	for _, r := range list {
		if r.Address != origin[0] {
			continue
		}
		known = true
		if i := slices.IndexFunc(t.Yes, func(y Yes) bool { return y.Project == r.Project }); i >= 0 {
			found, yes = append(found, r), t.Yes[i]
		}
	}
	switch {
	case !known:
		return none(NoProject)
	case len(found) == 0:
		return none(NoYes)
	case len(found) > 1:
		return none(TwoProjects)
	case !slices.Contains(yes.Repositories, found[0]):
		return none(NotCovered)
	}
	for _, addresses := range folder.Remotes {
		for _, address := range addresses {
			if address != "" && address != origin[0] && slices.ContainsFunc(list, func(r Repository) bool { return r.Address == address && r.Project != yes.Project }) {
				return none(OtherRemote)
			}
		}
	}
	return found[0], yes, ""
}

// Account says whose account did the work, with the words of the Cloud.
type Account string

const (
	Company Account = "company"
	Own     Account = "personal"
)

// whose says whose account did the work of a session, or why it does not count.
func (t Terms) whose(s *Session, yes Yes, account string) (Account, Reason) {
	if s.NamesAccount {
		name := s.Service + ":" + account
		switch {
		case account == "":
			return "", NoAccount
		case slices.Contains(t.Others, name):
			return "", OtherOrganisation
		case slices.Contains(t.Accounts, name):
			return Company, ""
		case s.Companies[name]:
			return "", OtherOrganisation
		}
	}
	if !slices.Contains(yes.Own, s.Service) || t.Personal[s.Service] == "" {
		return Own, OwnWithoutYes
	}
	return Own, ""
}
