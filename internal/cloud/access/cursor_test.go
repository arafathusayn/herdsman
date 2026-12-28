package access

import (
	"slices"
	"strings"
	"testing"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

func TestACursorEndsWhenAnythingItStandsForChanges(t *testing.T) {
	cursors, err := NewCursors([32]byte{1}, "first")
	if err != nil {
		t.Fatal(err)
	}
	other, err := NewCursors([32]byte{2}, "first")
	if err != nil {
		t.Fatal(err)
	}
	restored, err := NewCursors([32]byte{1}, "second")
	if err != nil {
		t.Fatal(err)
	}
	reader := func(store *memory, person string, signedIn int64, ch Channel, p *Policy) *Guard {
		return p.Within(store, Session{person, signedIn, ch}, nil)
	}
	full := func(change func(*memory)) *memory {
		store := office()
		store.all = append(store.all,
			ontology.Link{Kind: ontology.Tracks, From: "p", To: "l"},
			ontology.Link{Kind: ontology.Holds, From: "bob", To: "a", Since: 3})
		if change != nil {
			change(store)
		}
		return store
	}
	edit := func(kind ontology.Kind, change func(*ontology.Link)) func(*memory) {
		return func(m *memory) {
			for i := range m.all {
				if m.all[i].Kind == kind {
					change(&m.all[i])
				}
			}
		}
	}
	policy := mustBuiltin(t)
	newer, err := Load(builtin + "\n# another revision\n")
	if err != nil {
		t.Fatal(err)
	}
	mark, err := cursors.Mark(reader(full(nil), "bob", 100, Web, policy), TaskFeed, "place-17")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := cursors.Mark(reader(full(nil), "bob", 100, Web, policy), TaskFeed, "place-17")
	if strings.Contains(mark, "17") || again == mark {
		t.Error("a cursor shows its place, or is the same twice")
	}
	place := func(c *Cursors, g *Guard, a Action, cursor string) string {
		got, err := c.Place(g, a, cursor)
		if (err == nil) != (got != "") || err != nil && err != ErrDenied {
			t.Errorf("%q, %v", got, err)
		}
		return got
	}
	if got := place(cursors, reader(full(nil), "bob", 100, Web, policy), TaskFeed, mark); got != "place-17" {
		t.Errorf("nothing changed: %q", got)
	}
	drop := func(kind ontology.Kind) func(*memory) {
		return func(m *memory) {
			m.all = slices.DeleteFunc(m.all, func(l ontology.Link) bool { return l.Kind == kind })
		}
	}
	add := func(l ontology.Link) func(*memory) { return func(m *memory) { m.all = append(m.all, l) } }
	for name, got := range map[string]string{
		"another person": place(cursors, reader(full(func(m *memory) {
			m.all[1].From = "cat"
			edit(ontology.Holds, func(l *ontology.Link) { l.From = "cat" })(m)
		}), "cat", 100, Web, policy), TaskFeed, mark),
		"another sign-in":          place(cursors, reader(full(nil), "bob", 101, Web, policy), TaskFeed, mark),
		"another channel":          place(cursors, reader(full(nil), "bob", 100, Command, policy), TaskFeed, mark),
		"another action":           place(cursors, reader(full(nil), "bob", 100, Web, policy), TaskHistory, mark),
		"another table":            place(cursors, reader(full(nil), "bob", 100, Web, newer), TaskFeed, mark),
		"another server":           place(other, reader(full(nil), "bob", 100, Web, policy), TaskFeed, mark),
		"the role is gone":         place(cursors, reader(full(drop(ontology.ProjectAdmin)), "bob", 100, Web, policy), TaskFeed, mark),
		"the role is new":          place(cursors, reader(full(edit(ontology.ProjectAdmin, func(l *ontology.Link) { l.Since++ })), "bob", 100, Web, policy), TaskFeed, mark),
		"one project more":         place(cursors, reader(full(add(ontology.Link{Kind: ontology.ProjectMember, From: "bob", To: "q"})), "bob", 100, Web, policy), TaskFeed, mark),
		"a platform admin now":     place(cursors, reader(full(add(ontology.Link{Kind: ontology.PlatformAdmin, From: "bob", To: "org"})), "bob", 100, Web, policy), TaskFeed, mark),
		"another account more":     place(cursors, reader(full(add(ontology.Link{Kind: ontology.Holds, From: "bob", To: "b", Since: 3})), "bob", 100, Web, policy), TaskFeed, mark),
		"a new key":                place(cursors, reader(full(edit(ontology.Holds, func(l *ontology.Link) { l.Since++ })), "bob", 100, Web, policy), TaskFeed, mark),
		"after a return to a copy": place(restored, reader(full(nil), "bob", 100, Web, policy), TaskFeed, mark),
		"a changed cursor":         place(cursors, reader(full(nil), "bob", 100, Web, policy), TaskFeed, "A"+mark[1:]+"A"),
		"something else":           place(cursors, reader(full(nil), "bob", 100, Web, policy), TaskFeed, "%"),
		"nothing":                  place(cursors, reader(full(nil), "bob", 100, Web, policy), TaskFeed, ""),
	} {
		if got != "" {
			t.Errorf("%s: %q", name, got)
		}
	}
	// An admin who becomes a member at the same second is something else.
	asMember := place(cursors, reader(full(edit(ontology.ProjectAdmin, func(l *ontology.Link) { l.Kind = ontology.ProjectMember })), "bob", 100, Web, policy), TaskFeed, mark)
	if asMember != "" {
		t.Errorf("an admin who became a member: %q", asMember)
	}
	for n := range 4 {
		store := &failsAt{full(nil), n + 1}
		if got, err := cursors.Mark(policy.Within(store, Session{"bob", 100, Web}, nil), TaskFeed, "x"); err != ErrDenied || got != "" {
			t.Errorf("read %d fails: %q, %v", n+1, got, err)
		}
	}
	if _, err := cursors.Mark(reader(full(nil), "ann", 100, Web, policy), TaskFeed, "x"); err != ErrDenied {
		t.Errorf("somebody without a project: %v", err)
	}
	var gone *Guard
	if _, err := cursors.Mark(gone, TaskFeed, "x"); err != ErrDenied {
		t.Errorf("no guard: %v", err)
	}
}
