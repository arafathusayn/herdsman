package access

import "github.com/arafathusayn/herdsman/internal/cloud/ontology"

// Reach is who can lose a right to read when a link ends.
type Reach string

const (
	// ThatPerson is the one from whom the link goes.
	ThatPerson Reach = "that person"
	// TheProject is everybody who is in the project to which the link goes, as a member or
	// as an admin, and the person from whom it goes.
	TheProject Reach = "everybody in the project"
	// Everybody is each person of the Cloud.
	Everybody Reach = "everybody"
)

// LostWith says who can lose a right to read when a link of a kind ends. It can name more
// people than lose one, and never fewer: they ask again, which costs little. A kind that is
// not looked at here concerns everybody.
//
// Rights of a person come from their own links. But what a thing is in can come from links
// too: a person is in the projects of their links, so the others there lose the right to
// read about them.
func LostWith(kind ontology.Kind) Reach {
	switch kind {
	case ontology.BelongsTo, ontology.PlatformAdmin, ontology.Holds:
		return ThatPerson
	case ontology.ProjectAdmin, ontology.ProjectMember:
		return TheProject
	}
	return Everybody
}
