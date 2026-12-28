package access

import (
	"math"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// Attributes of a person that this package reads.
const (
	// removedAttr is there when the person was removed. What it says does not matter.
	removedAttr = "removed"
	// endedAttr has the time, in seconds, up to which every sign-in of the person ended.
	endedAttr = "access_ended"
)

// Session is a sign-in that was checked: whose it is, when it was made, and the way that
// the request came in.
type Session struct {
	Person   string
	SignedIn int64
	Channel  Channel
}

// neverEnds is a sign-in that nothing has ended.
const neverEnds = math.MaxInt64

// Graph is what the store offers to a decision, inside the transaction of the request.
type Graph interface {
	Node(id string) (ontology.Node, bool, error)
	LinksFrom(id string) ([]ontology.Link, error)
	LinksTo(id string) ([]ontology.Link, error)
	// Revision is a number that is another one after every change of a node or a link that
	// rights depend on: a role, an end of access, a connection, and also a task that comes
	// to another list, or a list or repository that comes to another project.
	Revision() (int64, error)
}

// subjectOf reads who a person is. Somebody who is not in the graph is nobody.
func subjectOf(g Graph, id string, signedIn int64) (subject, error) {
	n, ok, err := g.Node(id)
	if err != nil || !ok || n.Kind != ontology.Person {
		return subject{}, err
	}
	links, err := g.LinksFrom(id)
	if err != nil {
		return subject{}, err
	}
	s := subject{id: id, removed: isRemoved(n), ended: hasEnded(n, signedIn), admin: map[string]int64{}, member: map[string]int64{}, connections: map[string]int64{}}
	for _, l := range links {
		switch l.Kind {
		case ontology.PlatformAdmin:
			s.platformAdmin = true
		case ontology.ProjectAdmin:
			s.admin[l.To] = l.Since
		case ontology.ProjectMember:
			s.member[l.To] = l.Since
		case ontology.Holds:
			s.connections[l.To] = l.Since
		}
	}
	return s, nil
}

func isRemoved(n ontology.Node) bool {
	_, removed := n.Attrs[removedAttr]
	return removed
}

// hasEnded says whether a sign-in is not newer than the last time that all were ended. A
// time that cannot be read ends them too.
func hasEnded(n ontology.Node, signedIn int64) bool {
	text, ok := n.Attrs[endedAttr]
	if !ok {
		return false
	}
	ended, err := strconv.ParseInt(text, 10, 64)
	return err != nil || signedIn <= ended
}

// isLastPlatformAdmin says whether nobody else is a Platform Admin with access. Admins
// who were removed do not count.
func isLastPlatformAdmin(g Graph, person string) (bool, error) {
	own, err := g.LinksFrom(person)
	if err != nil {
		return false, err
	}
	for _, mine := range own {
		if mine.Kind != ontology.PlatformAdmin {
			continue
		}
		all, err := g.LinksTo(mine.To)
		if err != nil {
			return false, err
		}
		for _, l := range all {
			if l.Kind != ontology.PlatformAdmin || l.From == person {
				continue
			}
			n, ok, err := g.Node(l.From)
			if err != nil {
				return false, err
			}
			if ok && !isRemoved(n) {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

// PersonResource is a person's name and address. It does not say which projects they are
// in: each of those is a MembershipResource, and is asked for by itself.
func PersonResource(g Graph, id string) (Resource, error) {
	projects, err := ends(g.LinksFrom, id, ontology.ProjectAdmin, ontology.ProjectMember)
	return Resource{Type: Person, ID: id, Owner: Known(id), Projects: projects}, err
}

// ProjectResource is a project itself.
func ProjectResource(id string) Resource {
	return Resource{Type: Project, ID: id, Projects: Known([]string{id})}
}

// NewProjectResource is a project that does not exist yet.
func NewProjectResource() Resource { return Resource{Type: Project, Projects: Known([]string{})} }

// MembershipResource is that a person is in one project, and what they are there.
func MembershipResource(project, person string) Resource {
	return Resource{Type: Membership, ID: project + "/" + person, Owner: Known(person), Projects: Known([]string{project})}
}

// AppointmentResource is that a person runs one project. It is a type of its own, so that
// a permit for a membership can never make or end a Project Admin.
func AppointmentResource(project, person string) Resource {
	return Resource{Type: Appointment, ID: project + "/" + person, Owner: Known(person), Projects: Known([]string{project})}
}

// RepositoryResource is a repository's address. Which projects have it is not part of it.
func RepositoryResource(g Graph, id string) (Resource, error) {
	projects, err := ends(g.LinksTo, id, ontology.Includes)
	return Resource{Type: Repository, ID: id, Projects: projects}, err
}

// TaskListResource is a list at a task tool.
func TaskListResource(g Graph, id string) (Resource, error) {
	projects, err := ends(g.LinksTo, id, ontology.Tracks)
	return Resource{Type: TaskList, ID: id, Projects: projects}, err
}

// TaskResource is a task with its texts. It is in the projects of its list. A task without
// a list, or in two, is refused to everyone.
func TaskResource(g Graph, id string) (Resource, error) {
	res := Resource{Type: Task, ID: id, Item: Known(id)}
	lists, err := ends(g.LinksFrom, id, ontology.InList)
	if err != nil || len(lists.value) != 1 {
		return res, err
	}
	projects, err := ends(g.LinksTo, lists.value[0], ontology.Tracks)
	res.Projects = projects
	return res, err
}

// CommentResource is a comment on a task. Without an account here its author is "".
// The tool has to give the comment itself to a person's key, not only its task.
func CommentResource(task Resource, id, author string) Resource {
	return Resource{Type: Comment, ID: id, Owner: Known(author), Projects: task.Projects, Item: Known(id)}
}

// VersionResource is an older text of a task or a comment. The tool has to give that very
// version: that it gives the newest text proves nothing about an older one.
func VersionResource(of Resource, id string) Resource {
	return Resource{Type: Version, ID: id, Projects: of.Projects, Item: Known(id)}
}

// UsageResource is one record of usage, with the start of the work that it covers. The
// projects are those that were found when it arrived, with ProjectsOfWork; a link that is
// made later does not open old records.
func UsageResource(id, person string, projects []string, start int64) Resource {
	return Resource{Type: Usage, ID: id, Owner: Known(person), Projects: Known(projects), Time: Known(start)}
}

// OwnedResource is a connection or the platform rights of a person.
func OwnedResource(t Type, id, person string) Resource {
	return Resource{Type: t, ID: id, Owner: Known(person)}
}

// ProjectsOfWork says which projects a person's work in a repository belongs to: those that
// have the repository and the person now, and had both when the work began. Naming a
// foreign repository gives none, and so does work from before the person came.
func ProjectsOfWork(g Graph, person, repository string, start int64) ([]string, error) {
	s, err := subjectOf(g, person, neverEnds)
	if err != nil || s.removed {
		return nil, err
	}
	having, err := g.LinksTo(repository)
	if err != nil {
		return nil, err
	}
	var projects []string
	for _, l := range having {
		admin, runs := s.admin[l.From]
		member, in := s.member[l.From]
		if l.Kind == ontology.Includes && l.Since <= start && (runs && admin <= start || in && member <= start) {
			projects = append(projects, l.From)
		}
	}
	return projects, nil
}

// ends gives the other ends of a node's links of these kinds. After an error it is not
// known, which allows nothing.
func ends(links func(string) ([]ontology.Link, error), id string, kinds ...ontology.Kind) (Attr[[]string], error) {
	all, err := links(id)
	if err != nil {
		return Attr[[]string]{}, err
	}
	found := []string{}
	for _, l := range all {
		for _, kind := range kinds {
			switch {
			case l.Kind != kind:
			case l.From == id:
				found = append(found, l.To)
			default:
				found = append(found, l.From)
			}
		}
	}
	return Known(found), nil
}
