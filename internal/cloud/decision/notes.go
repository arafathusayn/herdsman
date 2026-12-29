package decision

import (
	"slices"
	"strings"

	"github.com/arafathusayn/herdsman/internal/cloud/access"
	"github.com/arafathusayn/herdsman/internal/cloud/audit"
	"github.com/arafathusayn/herdsman/internal/cloud/id"
)

// notes are the decisions of one request. They are written down after its transaction,
// because a refusal undoes that one.
type notes struct {
	all []access.Entry
	// list says that rows were asked for, and not one thing by its id.
	list bool
}

func (n *notes) take(e access.Entry) error { n.all = append(n.all, e); return nil }

func (n *notes) last() access.Decision {
	if len(n.all) == 0 {
		return access.Decision{}
	}
	return n.all[len(n.all)-1].Decision
}

// allowed says that the rights said yes to everything.
func (n *notes) allowed() bool {
	return len(n.all) > 0 && !slices.ContainsFunc(n.all, func(e access.Entry) bool { return !e.Allow })
}

// rule is the name of the last decision, as the audit has it.
func (n *notes) rule() string { return word(n.last().Rule) }

// word writes the name of a rule as the audit can hold it, which takes ids only.
func word(rule string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case id.Check(string(r)) != nil:
			return -1
		}
		return r
	}, rule)
}

// many stands in the audit for what a list was about.
const many = "list"

// lines gives one entry for each action and rule of a request, and not one for each row of
// a list. A refusal says so, and but says what became of something that was allowed.
func (n *notes) lines(but string) []audit.Entry {
	var out []audit.Entry
	at := map[audit.Entry]int{}
	for _, e := range n.all {
		rule := word(e.Rule)
		switch {
		case !e.Allow:
			rule = "refused:" + rule
		case but != "":
			rule = but + ":" + rule
		}
		kind := audit.Entry{Actor: e.Person, Action: string(e.Action), Rule: rule}
		i, seen := at[kind]
		if !seen {
			i = len(out)
			at[kind], out = i, append(out, kind)
			out[i].Object = e.ID
		}
		if n.list || out[i].Object != e.ID || e.ID == "" {
			out[i].Object = many
		}
	}
	return out
}
