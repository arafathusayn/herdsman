package ontology

import (
	"errors"
	"testing"
)

// made is a link as it is stored for the first time.
func made(kind Kind, from, to string) Link {
	return Link{Kind: kind, From: from, To: to, Since: EarliestTime, Generation: 1}
}

func TestNodesFitTheirKind(t *testing.T) {
	r := Builtin()
	for name, c := range map[string]struct {
		node Node
		want error
	}{
		"complete":             {Node{"p", Project, map[string]string{"name": "Site"}}, nil},
		"an attribute missing": {Node{"p", Project, nil}, ErrInvalid},
		"an unknown attribute": {Node{"p", Project, map[string]string{"name": "Site", "color": "red"}}, ErrInvalid},
		"no id":                {Node{"", Project, map[string]string{"name": "Site"}}, ErrInvalid},
		"an unknown kind":      {Node{"p", "client", nil}, ErrUnknown},
		"a person":             {person("name", "A", "email", "a@example.com"), nil},
		"access was ended":     {person("email", "a@example.com", "access_ended", "1800000000000"), nil},
		"was removed":          {person("email", "a@example.com", "removed", "1800000000000"), nil},
		"was purged":           {person("removed", "1800000000000"), nil},
		"was emptied":          {person("removed", "1800000000000", "email", "", "name", ""), nil},
		"nobody":               {Node{"a", Person, map[string]string{"issuer": "i", "email": "a@example.com"}}, ErrInvalid},
		"a list of no space":   {Node{"l", TaskList, map[string]string{"tool": "x", "native_id": "1"}}, ErrInvalid},
		// The key of a tool must not end up in the graph, which many can read.
		"an account with a key": {Node{"a", Account, map[string]string{"tool": "x", "native_id": "1", "key": "k"}}, ErrInvalid},
	} {
		if err := r.CheckNode(c.node); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func person(more ...string) Node {
	attrs := map[string]string{"issuer": "i", "subject": "s"}
	for i := 0; i < len(more); i += 2 {
		attrs[more[i]] = more[i+1]
	}
	return Node{"a", Person, attrs}
}

func TestLinksFitTheirKind(t *testing.T) {
	r := Builtin()
	node := func(id string, kind Kind) Node { return Node{ID: id, Kind: kind} }
	list, project, other := node("l", TaskList), node("p", Project), node("q", Project)
	stored := []Link{made(Tracks, "p", "l"), made(ProjectMember, "a", "p")}
	for name, c := range map[string]struct {
		link     Link
		from, to Node
		want     error
	}{
		"a member":                   {made(ProjectMember, "b", "p"), node("b", Person), project, nil},
		"a member twice":             {made(ProjectMember, "a", "p"), node("a", Person), project, ErrInvalid},
		"in a second project":        {made(ProjectMember, "a", "q"), node("a", Person), other, nil},
		"a repository as a member":   {made(ProjectMember, "r", "p"), node("r", Repository), project, ErrInvalid},
		"a list in two projects":     {made(Tracks, "q", "l"), other, list, ErrInvalid},
		"an unknown link":            {made("likes", "a", "p"), node("a", Person), project, ErrUnknown},
		"nodes that are not its own": {made(ProjectMember, "b", "p"), node("a", Person), project, ErrInvalid},
	} {
		if err := r.CheckLink(c.link, c.from, c.to, stored); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	for name, change := range map[string]func(*Link){
		"a time in seconds": func(l *Link) { l.Since = 1_800_000_000 },
		"no generation":     func(l *Link) { l.Generation = 0 },
	} {
		link := made(ProjectMember, "b", "p")
		change(&link)
		if err := r.CheckLink(link, node("b", Person), project, nil); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What was stored before a new kind came stays valid without a change.
func TestNewKindsLeaveOldRowsAlone(t *testing.T) {
	r := Builtin()
	old := []Node{
		{"p", Project, map[string]string{"name": "Site"}},
		{"a", Person, map[string]string{"issuer": "i", "subject": "s", "email": "a@example.com"}},
	}
	if err := r.Add([]NodeType{{Kind: "client", Needs: []string{"name"}}}, []LinkType{{Kind: "for_client", From: Project, To: "client"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.Extend(Project, "color"); err != nil {
		t.Fatal(err)
	}
	for _, n := range append(old, Node{"q", Project, map[string]string{"name": "Shop", "color": "red"}}) {
		if err := r.CheckNode(n); err != nil {
			t.Error(err)
		}
	}
	if err := Builtin().CheckNode(Node{"q", Project, map[string]string{"name": "Shop", "color": "red"}}); err == nil {
		t.Error("another registry has the new attribute too")
	}
	client := Node{"c", "client", map[string]string{"name": "Shop"}}
	if err := errors.Join(r.CheckNode(client), r.CheckLink(made("for_client", "p", "c"), old[0], client, nil)); err != nil {
		t.Error(err)
	}
}

func TestKindsThatExistCannotChange(t *testing.T) {
	r := Builtin()
	for name, err := range map[string]error{
		"a node again":              r.Add([]NodeType{{Kind: Project}}, nil),
		"a link again":              r.Add(nil, []LinkType{{Kind: Includes, From: Person, To: Person}}),
		"a link to an unknown kind": r.Add([]NodeType{{Kind: "client"}}, []LinkType{{Kind: "x", From: "client", To: "gone"}}),
		"no name":                   r.Add([]NodeType{{}}, nil),
		"an attribute again":        r.Extend(Project, "name"),
		"attributes of an unknown":  r.Extend("gone", "x"),
	} {
		if err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// The third one named a good node too. All or none: it must not be there.
	if err := r.CheckNode(Node{ID: "c", Kind: "client"}); !errors.Is(err, ErrUnknown) {
		t.Errorf("half of a refused change was kept: %v", err)
	}
}

// How many links of a kind a node can have, at its start and at its end.
func TestHowManyLinksANodeCanHave(t *testing.T) {
	r := Builtin()
	seen := 0
	for kind, want := range map[Kind]struct{ from, to bool }{ // whether a second one is allowed
		BelongsTo: {false, true}, PlatformAdmin: {false, true}, ProjectAdmin: {true, true}, ProjectMember: {true, true},
		PartOf: {false, true}, Includes: {true, true}, Tracks: {true, false}, InList: {false, true}, About: {true, true},
		AssignedTo: {true, true}, Holds: {true, false},
	} {
		l := r.links[kind]
		seen++
		second := func(from, to string, stored Kind) error {
			return r.CheckLink(made(kind, from, to), Node{ID: from, Kind: l.From}, Node{ID: to, Kind: l.To}, []Link{{Kind: stored, From: "a", To: "b"}})
		}
		if err := second("a", "c", kind); (err == nil) != want.from {
			t.Errorf("a second %s from one node: %v", kind, err)
		}
		if err := second("c", "b", kind); (err == nil) != want.to {
			t.Errorf("a second %s to one node: %v", kind, err)
		}
		if err := second("a", "b", "another"); err != nil {
			t.Errorf("%s beside a link of another kind: %v", kind, err)
		}
	}
	if seen != len(r.links) {
		t.Errorf("%d kinds of links, and %d are here", len(r.links), seen)
	}
}
