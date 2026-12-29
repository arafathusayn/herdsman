// Package ontology says which kinds of things Herdsman Cloud knows and how they can be
// linked. The kinds are data: a new one is added to a Registry, and what was stored
// before stays valid, because no kind that exists can change its meaning. The package
// has rules only; whoever stores nodes and links asks it first.
package ontology

import (
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Kind names a type of node or link. It is stored with each of them.
type Kind string

// The built-in kinds of nodes.
const (
	Organisation Kind = "organisation"
	Person       Kind = "person"
	Project      Kind = "project"
	Repository   Kind = "repository"
	TaskList     Kind = "task_list"
	Task         Kind = "task"
	// Account is a person's account at a task tool. It never holds the access key.
	// A new key for the same account is a new link to it.
	Account Kind = "account"
)

// The built-in kinds of links.
const (
	BelongsTo     Kind = "belongs_to"
	PlatformAdmin Kind = "platform_admin_of"
	ProjectAdmin  Kind = "admin_of"
	ProjectMember Kind = "member_of"
	PartOf        Kind = "part_of"
	Includes      Kind = "includes"
	Tracks        Kind = "tracks"
	InList        Kind = "in_list"
	About         Kind = "about"
	AssignedTo    Kind = "assigned_to"
	Holds         Kind = "holds"
)

// Node is a thing: a person, a project and so on.
type Node struct {
	ID    string
	Kind  Kind
	Attrs map[string]string
}

// Link joins two nodes. Since is when it began to hold, in milliseconds since 1970.
// Generation counts the links of this kind between these two nodes, from 1: one that ended
// and was made again is another link. The store never dates two changes alike, but what a
// link is does not depend on that.
type Link struct {
	Kind       Kind
	From, To   string
	Since      int64
	Generation int64
}

// EarliestTime is in the year 2001. A smaller number is not in milliseconds.
const EarliestTime = 1_000_000_000_000

// CheckNumbers refuses a link without a generation, or with a time in seconds.
func (l Link) CheckNumbers() error {
	if l.Since < EarliestTime || l.Generation < 1 {
		return fmt.Errorf("ontology: %s of %s and %s, generation %d since %d, %w", l.Kind, l.From, l.To, l.Generation, l.Since, ErrInvalid)
	}
	return nil
}

// NodeType describes a kind of node by the attributes that it needs and may have.
type NodeType struct {
	Kind     Kind
	Needs    []string
	Optional []string
}

// LinkType describes a kind of link by the kinds that it joins.
type LinkType struct {
	Kind     Kind
	From, To Kind
	// OneFrom allows a node one such link that starts at it; OneTo one that ends at it.
	// Both are about links that hold now. The store must provide a unique index for each,
	// because CheckLink sees only what its caller has read.
	OneFrom, OneTo bool
}

var (
	// ErrUnknown reports a kind that is not registered.
	ErrUnknown = errors.New("unknown kind")
	// ErrInvalid reports a node or link that does not fit its kind.
	ErrInvalid = errors.New("does not fit its kind")
)

// Registry holds the kinds. Add and Extend are for the start of the program, before
// anything else uses the registry.
type Registry struct {
	nodes map[Kind]NodeType
	links map[Kind]LinkType
}

// Builtin returns the kinds that every Cloud has.
func Builtin() *Registry {
	r := &Registry{nodes: map[Kind]NodeType{}, links: map[Kind]LinkType{}}
	err := r.Add([]NodeType{
		{Kind: Organisation, Needs: []string{"name", "domain"}},
		// The address and the name go when a person is purged. Who they are at the provider
		// stays, so that they cannot come back by signing in.
		{Kind: Person, Needs: []string{"issuer", "subject"}, Optional: []string{"email", "name", "removed", "access_ended"}},
		{Kind: Project, Needs: []string{"name"}, Optional: []string{"archived"}},
		{Kind: Repository, Needs: []string{"address"}},
		{Kind: TaskList, Needs: []string{"tool", "workspace", "native_id"}, Optional: []string{"name"}},
		// A task has no native_id as long as the tool does not have it.
		{Kind: Task, Needs: []string{"title"}, Optional: []string{"native_id", "status", "archived"}},
		{Kind: Account, Needs: []string{"tool", "native_id"}},
	}, []LinkType{
		{Kind: BelongsTo, From: Person, To: Organisation, OneFrom: true},
		{Kind: PlatformAdmin, From: Person, To: Organisation, OneFrom: true},
		{Kind: ProjectAdmin, From: Person, To: Project},
		{Kind: ProjectMember, From: Person, To: Project},
		{Kind: PartOf, From: Project, To: Organisation, OneFrom: true},
		{Kind: Includes, From: Project, To: Repository},
		// Two projects with one list would show each the tasks of the other. The store must provide:
		// CREATE UNIQUE INDEX link_one_project_of_a_list ON link(dst) WHERE kind = 'tracks' AND to_at IS NULL
		{Kind: Tracks, From: Project, To: TaskList, OneTo: true},
		{Kind: InList, From: Task, To: TaskList, OneFrom: true},
		{Kind: About, From: Task, To: Repository},
		{Kind: AssignedTo, From: Task, To: Person},
		// A tool's account of two people would let one write as the other. The store must provide:
		// CREATE UNIQUE INDEX link_one_person_of_an_account ON link(dst) WHERE kind = 'holds' AND to_at IS NULL
		{Kind: Holds, From: Person, To: Account, OneTo: true},
	})
	if err != nil {
		panic(err) // the lists above are constant, and a test calls this
	}
	return r
}

// Add registers new kinds, all or none. It refuses a kind that exists, because rows of
// it are stored already.
func (r *Registry) Add(nodes []NodeType, links []LinkType) error {
	allNodes, allLinks := maps.Clone(r.nodes), maps.Clone(r.links)
	for _, n := range nodes {
		if _, dup := allNodes[n.Kind]; dup || n.Kind == "" {
			return fmt.Errorf("ontology: node kind %q is empty or exists", n.Kind)
		}
		allNodes[n.Kind] = n
	}
	for _, l := range links {
		if _, dup := allLinks[l.Kind]; dup || l.Kind == "" {
			return fmt.Errorf("ontology: link kind %q is empty or exists", l.Kind)
		}
		for _, end := range []Kind{l.From, l.To} {
			if _, ok := allNodes[end]; !ok {
				return fmt.Errorf("ontology: link kind %s: %w: %s", l.Kind, ErrUnknown, end)
			}
		}
		allLinks[l.Kind] = l
	}
	r.nodes, r.links = allNodes, allLinks
	return nil
}

// Extend adds optional attributes to a kind of node. Old nodes lack them, so they can
// never be needed ones.
func (r *Registry) Extend(kind Kind, optional ...string) error {
	n, ok := r.nodes[kind]
	if !ok {
		return fmt.Errorf("ontology: %w: %s", ErrUnknown, kind)
	}
	for _, name := range optional {
		if slices.Contains(n.Needs, name) || slices.Contains(n.Optional, name) {
			return fmt.Errorf("ontology: %s has an attribute %s", kind, name)
		}
	}
	n.Optional = append(slices.Clone(n.Optional), optional...)
	r.nodes[kind] = n
	return nil
}

// Nodes lists the kinds of nodes, sorted.
func (r *Registry) Nodes() []Kind { return slices.Sorted(maps.Keys(r.nodes)) }

// Links lists the kinds of links, sorted.
func (r *Registry) Links() []Kind { return slices.Sorted(maps.Keys(r.links)) }

// Link describes a kind of link.
func (r *Registry) Link(kind Kind) (LinkType, bool) { l, ok := r.links[kind]; return l, ok }

// CheckNode says whether a node can be stored.
func (r *Registry) CheckNode(n Node) error {
	kind, ok := r.nodes[n.Kind]
	if !ok {
		return fmt.Errorf("ontology: %w: %s", ErrUnknown, n.Kind)
	}
	if n.ID == "" {
		return fmt.Errorf("ontology: a %s without an id %w", n.Kind, ErrInvalid)
	}
	for _, name := range kind.Needs {
		if n.Attrs[name] == "" {
			return fmt.Errorf("ontology: %s %s without %s %w", n.Kind, n.ID, name, ErrInvalid)
		}
	}
	for name := range n.Attrs {
		if !slices.Contains(kind.Needs, name) && !slices.Contains(kind.Optional, name) {
			return fmt.Errorf("ontology: %s %s with %s %w", n.Kind, n.ID, name, ErrInvalid)
		}
	}
	return nil
}

// CheckLink says whether a link between these nodes can be stored beside the links that
// both have now.
func (r *Registry) CheckLink(l Link, from, to Node, stored []Link) error {
	kind, ok := r.links[l.Kind]
	if !ok {
		return fmt.Errorf("ontology: %w: %s", ErrUnknown, l.Kind)
	}
	if from.ID != l.From || to.ID != l.To || from.Kind != kind.From || to.Kind != kind.To {
		return fmt.Errorf("ontology: %s from %s to %s %w", l.Kind, from.Kind, to.Kind, ErrInvalid)
	}
	if err := l.CheckNumbers(); err != nil {
		return err
	}
	for _, other := range stored {
		if other.Kind != l.Kind {
			continue
		}
		if other.From == l.From && (kind.OneFrom || other.To == l.To) || other.To == l.To && kind.OneTo {
			return fmt.Errorf("ontology: a second %s of %s and %s %w", l.Kind, l.From, l.To, ErrInvalid)
		}
	}
	return nil
}
