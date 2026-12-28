package access

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"fmt"
	"maps"
	"slices"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// Cursors makes and reads the marks with which somebody goes on in a list or a feed. A
// mark is encrypted: the place in it would tell how many rows were left out.
type Cursors struct {
	box   cipher.AEAD
	epoch string
}

// NewCursors takes 32 random bytes that only the server has, and the epoch of the
// installation, which is another one after each return to a copy.
func NewCursors(key [32]byte, epoch string) (*Cursors, error) {
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	box, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	return &Cursors{box, epoch}, nil
}

// Question is what a list was asked. Method is the call, and Text is the rest of the
// question in one fixed form, with every filter and the order, without the cursor. Two
// questions with different answers must not have the same Text.
//
// Projects are those that the query was limited to, from the same value that the query was
// built with. Without any, it was about all that the person may see. A change in another
// project does not end the cursor, so one that is missing here would go unnoticed. To
// name a project gives no right to it.
type Question struct {
	Method, Text string
	Projects     []string
}

func (q Question) asks(project string) bool {
	return len(q.Projects) == 0 || slices.Contains(q.Projects, project)
}

// listed are the kinds of links that bring a thing of a type into somebody's list. Usage
// and the audit have none: what somebody sees of them depends on their own links only.
var listed = map[Type][]ontology.Kind{
	Person:     {ontology.BelongsTo, ontology.ProjectAdmin, ontology.ProjectMember},
	Project:    {ontology.PartOf},
	Membership: {ontology.ProjectAdmin, ontology.ProjectMember},
	Repository: {ontology.Includes},
	TaskList:   {ontology.Tracks},
	Task:       {ontology.Tracks},
	Comment:    {ontology.Tracks},
	Version:    {ontology.Tracks},
	Connection: {ontology.Holds},
	Rights:     {ontology.PlatformAdmin},
}

// shown gives the links that bring things of this type before this person, in the projects
// that were asked for and in a fixed order. When one of them comes or goes, the list is
// another one. All of them are in what the person may see, so a list that starts again
// tells nothing about the rest.
func shown(g Graph, s subject, q Question, terms Terms) ([]ontology.Link, error) {
	kinds, places := listed[terms.Type], slices.Sorted(maps.Keys(terms.Projects))
	if len(kinds) == 0 {
		return nil, nil
	}
	if terms.All {
		// A Platform Admin sees all projects of the organisation, or the accounts of all its
		// people. The organisation is at the end of one of their own links.
		through := ontology.PartOf
		if terms.Type == Connection {
			through = ontology.BelongsTo
		}
		for _, own := range s.links {
			parts, err := ends(g.LinksTo, own.To, through)
			if err != nil {
				return nil, err
			}
			places = append(places, own.To)
			places = append(places, parts.value...)
		}
	}
	places = slices.DeleteFunc(places, func(place string) bool { return !q.asks(place) })
	var out []ontology.Link
	for _, place := range places {
		for _, read := range []func(string) ([]ontology.Link, error){g.LinksFrom, g.LinksTo} {
			links, err := read(place)
			if err != nil {
				return nil, err
			}
			for _, l := range links {
				if slices.Contains(kinds, l.Kind) {
					out = append(out, l)
				}
			}
		}
	}
	slices.SortFunc(out, compareLinks)
	return slices.Compact(out), nil
}

// scope is what a cursor belongs to: the installation and the table, the person, their
// sign-in and connections, the question, and, in the projects that were asked for, their
// roles and what the list is made of. A link that went and came back is another one. Of
// the items it has only the number that changes when one came or went, so an answer of a
// tool that is not clear ends no cursor. ok is false for somebody who may see nothing of
// what was asked for.
func (c *Cursors) scope(g *Guard, a Action, q Question) (scope []byte, ok bool) {
	// A cursor is read before the tools are asked, because it says which items come next.
	terms := g.terms(a)
	if c == nil || c.box == nil || q.Method == "" {
		return nil, false
	}
	if len(q.Projects) > 0 && !slices.Contains(terms.Needs, FactProjects) {
		return nil, false // such things are in no project
	}
	// The question can only take away from what is allowed.
	maps.DeleteFunc(terms.Projects, func(project string, _ int64) bool { return !q.asks(project) })
	if terms.nowhere() {
		return nil, false
	}
	s, err := subjectOf(g.graph, g.session.Person, g.session.SignedIn)
	if err != nil {
		return nil, false
	}
	list, err := shown(g.graph, s, q, terms)
	if err != nil {
		return nil, false
	}
	own := slices.DeleteFunc(s.links, func(l ontology.Link) bool {
		return (l.Kind == ontology.ProjectAdmin || l.Kind == ontology.ProjectMember) && !q.asks(l.To)
	})
	asked := slices.Compact(slices.Sorted(slices.Values(q.Projects)))
	scope = fmt.Appendf(nil, "%q %x %q %q %q %q %q %d %q", c.epoch, g.policy.revision, a, q.Method, q.Text, asked, s.id, g.session.SignedIn, g.session.Channel)
	for _, links := range [][]ontology.Link{own, list} {
		scope = append(scope, '|')
		for _, l := range links {
			scope = fmt.Appendf(scope, " %q %q %q %d", l.Kind, l.From, l.To, l.Generation)
		}
	}
	if terms.OnlyItems {
		for _, project := range slices.Sorted(maps.Keys(terms.Projects)) {
			seen, err := g.graph.Seen(s.id, project)
			if err != nil {
				return nil, false
			}
			scope = fmt.Appendf(scope, "|%d", seen)
		}
	}
	return scope, true
}

// Mark gives a cursor for a place in the answer to this question.
func (c *Cursors) Mark(g *Guard, a Action, q Question, place string) (string, error) {
	scope, ok := c.scope(g, a, q)
	if !ok {
		return "", g.answer(a, Resource{}, refuse("there is no list to go on in"))
	}
	return base64.RawURLEncoding.EncodeToString(c.box.Seal(nil, nil, []byte(place), scope)), nil
}

// Place reads a cursor. When it is of another question, or when the person, their rights,
// the table or what the list is made of have changed since, it is refused, and the reader
// starts again from the beginning.
func (c *Cursors) Place(g *Guard, a Action, q Question, cursor string) (string, error) {
	scope, ok := c.scope(g, a, q)
	if !ok {
		return "", g.answer(a, Resource{}, refuse("there is no list to go on in"))
	}
	// The decoder gives what it could read also when the rest is wrong, and it skips line
	// ends. Only the text that Mark wrote is a cursor.
	closed, _ := base64.RawURLEncoding.DecodeString(cursor)
	if base64.RawURLEncoding.EncodeToString(closed) != cursor {
		return "", g.answer(a, Resource{}, refuse("not a cursor"))
	}
	place, err := c.box.Open(nil, nil, closed, scope)
	if err != nil {
		return "", g.answer(a, Resource{}, refuse("the cursor is of another list or of older rights"))
	}
	return string(place), nil
}
