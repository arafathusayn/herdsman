package access

import (
	"cmp"
	"math"
	"slices"
	"strconv"

	"github.com/arafathusayn/herdsman/internal/cloud/ontology"
)

// Attributes of a person that this package reads.
const (
	// removedAttr is there when the person was removed. What it says does not matter.
	removedAttr = "removed"
	// endedAttr has the time, in milliseconds since 1970, up to which every sign-in of the person ended.
	endedAttr = "access_ended"
)

// Session is a sign-in that was checked: whose it is, when it was made, in milliseconds
// since 1970, and the way that the request came in.
//
// This package has no clock. Whoever makes a Session has checked, in this transaction,
// that the token and its family still hold and that the 24 hours are not over, and does so
// again when a job is sent out, when its result is stored and when an answer leaves.
type Session struct {
	Person   string
	SignedIn int64
	Channel  Channel
}

// neverEnds is a sign-in that nothing has ended.
const neverEnds = math.MaxInt64

// Graph is what the store offers to a decision, inside the transaction of the request. A
// decision relies on this:
//
//   - It is one installation. Links are only those that hold now, and the ontology has
//     checked them and both of their ends.
//   - A read gives everything or an error, never a part.
//   - An id is never used again. A link that is made again has the next generation.
//   - Somebody who comes back after a removal gets none of the old links back.
//   - A change of a membership never touches an appointment, and to end the sign-ins of an
//     admin does not dismiss them. What keeps the last Platform Admin is read in the
//     transaction that writes, and there is one writer at a time.
type Graph interface {
	Node(id string) (ontology.Node, bool, error)
	LinksFrom(id string) ([]ontology.Link, error)
	LinksTo(id string) ([]ontology.Link, error)
	// Revision is a number that is another one after every change of a node or a link that
	// rights depend on: a role, an end of access, a connection, and also a task that comes
	// to another list, or a list or repository that comes to another project.
	Revision() (int64, error)
	// Seen is a number for one person and one project. It is another one after an item of
	// the project's list came or went for this person: a tool clearly gave or refused it to
	// their present key, and had said the opposite before, or it left the list. An answer
	// that is not clear changes nothing. It never tells about other people.
	Seen(person, project string) (int64, error)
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
			s.connections[l.To] = l.Generation
		default:
			continue
		}
		if err := l.CheckNumbers(); err != nil {
			return subject{}, err
		}
		s.links = append(s.links, l)
	}
	slices.SortFunc(s.links, compareLinks)
	return s, nil
}

func compareLinks(a, b ontology.Link) int {
	return cmp.Or(cmp.Compare(a.Kind, b.Kind), cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To), cmp.Compare(a.Generation, b.Generation))
}

func isRemoved(n ontology.Node) bool {
	_, removed := n.Attrs[removedAttr]
	return removed
}

// hasEnded says whether a sign-in is not newer than the last time that all were ended. A
// time that cannot be read, or that is not in milliseconds, ends them too.
func hasEnded(n ontology.Node, signedIn int64) bool {
	text, ok := n.Attrs[endedAttr]
	if !ok {
		return false
	}
	ended, err := strconv.ParseInt(text, 10, 64)
	return err != nil || ended < ontology.EarliestTime || signedIn <= ended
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
			if ok && n.Kind == ontology.Person && !isRemoved(n) {
				return false, nil
			}
		}
		return true, nil
	}
	return false, nil
}

// PersonResource is a person's name and address. It does not say which projects they are
// in: each of those is a MembershipResource, and is asked for by itself. Whether they are a
// Platform Admin is a RightsResource: an answer that others get must leave it out.
func PersonResource(g Graph, id string) (Resource, error) {
	projects, err := ends(g.LinksFrom, id, ontology.ProjectAdmin, ontology.ProjectMember)
	return Resource{Type: Person, ID: id, Owner: Known(id), Projects: projects}, err
}

// ProjectResource is a project itself.
func ProjectResource(id string) Resource {
	return Resource{Type: Project, ID: id, Projects: Known([]string{id})}
}

// NewProjectResource is a project that does not exist yet, with the id that it will have.
func NewProjectResource(id string) Resource {
	return Resource{Type: Project, ID: id, Projects: Known([]string{})}
}

// MembershipResource is that a person is in one project, or is to be.
func MembershipResource(g Graph, project, person string) (Resource, error) {
	link, err := linkOf(g, ontology.Link{Kind: ontology.ProjectMember, From: person, To: project})
	return Resource{Type: Membership, ID: project + "/" + person, Owner: Known(person), Projects: Known([]string{project}), Link: link}, err
}

// AppointmentResource is that a person runs one project, or is to. It is a type of its
// own, so that a permit for a membership can never make or end a Project Admin.
func AppointmentResource(g Graph, project, person string) (Resource, error) {
	link, err := linkOf(g, ontology.Link{Kind: ontology.ProjectAdmin, From: person, To: project})
	return Resource{Type: Appointment, ID: project + "/" + person, Owner: Known(person), Projects: Known([]string{project}), Link: link}, err
}

// RepositoryResource is a repository's address. Which projects have it is not part of it.
func RepositoryResource(g Graph, id string) (Resource, error) {
	projects, err := ends(g.LinksTo, id, ontology.Includes)
	return Resource{Type: Repository, ID: id, Projects: projects}, err
}

// ProjectRepositoryResource is that one repository is in one project, or is to be.
func ProjectRepositoryResource(g Graph, project, repository string) (Resource, error) {
	link, err := linkOf(g, ontology.Link{Kind: ontology.Includes, From: project, To: repository})
	return Resource{Type: ProjectRepository, ID: project + "/" + repository, Projects: Known([]string{project}), Link: link}, err
}

// ProjectListResource is that one list at a task tool is in one project, or is to be.
func ProjectListResource(g Graph, project, list string) (Resource, error) {
	link, err := linkOf(g, ontology.Link{Kind: ontology.Tracks, From: project, To: list})
	return Resource{Type: ProjectList, ID: project + "/" + list, Projects: Known([]string{project}), Link: link}, err
}

// TaskListResource is a list at a task tool. A list is in one project at a time. One that
// is in two is refused to everyone.
func TaskListResource(g Graph, id string) (Resource, error) {
	res := Resource{Type: TaskList, ID: id}
	projects, err := ends(g.LinksTo, id, ontology.Tracks)
	if len(projects.value) <= 1 {
		res.Projects = projects
	}
	return res, err
}

// TaskResource is a task with its texts. It is in the project of its list. A task without
// a list, or in two, is refused to everyone, and so is one that the tool does not have: a
// draft that waits is not a Task.
func TaskResource(g Graph, id string) (Resource, error) {
	res := Resource{Type: Task, ID: id}
	lists, err := ends(g.LinksFrom, id, ontology.InList)
	if err != nil || len(lists.value) != 1 {
		return res, err
	}
	list, _, err := g.Node(lists.value[0])
	if err != nil {
		return res, err
	}
	in, err := TaskListResource(g, list.ID)
	res.Projects = in.Projects
	if err != nil || len(in.Projects.value) != 1 {
		return res, err
	}
	project := in.Projects.value[0]
	link, err := linkOf(g, ontology.Link{Kind: ontology.Tracks, From: project, To: list.ID})
	if err != nil {
		return res, err
	}
	task, _, err := g.Node(id)
	if err != nil {
		return res, err
	}
	res.Item = Known(Item{
		Tool: list.Attrs["tool"], Workspace: list.Attrs["workspace"], Project: project, List: list.ID, Generation: link.value.Generation,
		Kind: Task, ID: task.Attrs["native_id"],
	})
	return res, nil
}

// CommentResource is a comment on a task, by the tool's id for it. Without an account here
// its author is "". The tool has to give the comment itself to a person's key, not only
// its task.
func CommentResource(task Resource, id, author string) Resource {
	item := task.Item
	item.value.Kind, item.value.ID = Comment, id
	return Resource{Type: Comment, ID: id, Owner: Known(author), Projects: task.Projects, Item: item}
}

// VersionResource is an older text of a task or a comment. The tool has to give that very
// version: that it gives the newest text proves nothing about an older one.
func VersionResource(of Resource, id string) Resource {
	item := of.Item
	item.value.Version, item.known = id, item.known && id != ""
	return Resource{Type: Version, ID: id, Projects: of.Projects, Item: item}
}

// UsageResource is one record of usage, with the start of the work that it covers. It
// belongs to one project or, with "", to none. Which one was decided when the record was
// accepted, from the times in which that project had the person and the repository. It is
// stored with the record, and what is linked today plays no part.
func UsageResource(id, person, project string, start int64) Resource {
	projects := []string{}
	if project != "" {
		projects = []string{project}
	}
	return Resource{Type: Usage, ID: id, Owner: Known(person), Projects: Known(projects), Time: Known(start)}
}

// ConnectionResource is that a person's account at a task tool is connected, or is to be.
func ConnectionResource(g Graph, person, account string) (Resource, error) {
	link, err := linkOf(g, ontology.Link{Kind: ontology.Holds, From: person, To: account})
	return Resource{Type: Connection, ID: account, Owner: Known(person), Link: link}, err
}

// MCPClientResource is an AI tool that may ask people for access, or is to.
func MCPClientResource(id string) Resource { return Resource{Type: MCPClient, ID: id} }

// MCPGrantResource is that this person let an AI tool read for them, or is asked to.
func MCPGrantResource(id, person string) Resource {
	return Resource{Type: MCPGrant, ID: id, Owner: Known(person)}
}

// RightsResource is that a person is a Platform Admin, or is to be.
func RightsResource(g Graph, person string) (Resource, error) {
	link, err := linkOf(g, ontology.Link{Kind: ontology.PlatformAdmin, From: person})
	return Resource{Type: Rights, ID: person, Owner: Known(person), Link: link}, err
}

// linkOf finds a link as it is now, by its kind and its ends. When there is none, it gives
// back what was asked for, which has no generation. Two at once are not known. A person
// is Platform Admin of one organisation at most, so that link is found without its end.
func linkOf(g Graph, want ontology.Link) (Attr[ontology.Link], error) {
	all, err := g.LinksFrom(want.From)
	if err != nil {
		return Attr[ontology.Link]{}, err
	}
	found := slices.DeleteFunc(slices.Clone(all), func(l ontology.Link) bool {
		return l.Kind != want.Kind || l.To != want.To && want.Kind != ontology.PlatformAdmin
	})
	switch len(found) {
	case 0:
		return Known(want), nil
	case 1:
		if err := found[0].CheckNumbers(); err != nil {
			return Attr[ontology.Link]{}, err
		}
		return Known(found[0]), nil
	}
	return Attr[ontology.Link]{}, nil
}

// ends gives the other ends of a node's links of these kinds, sorted. After an error it is
// not known, which allows nothing.
func ends(links func(string) ([]ontology.Link, error), id string, kinds ...ontology.Kind) (Attr[[]string], error) {
	all, err := links(id)
	if err != nil {
		return Attr[[]string]{}, err
	}
	found := []string{}
	for _, l := range all {
		switch {
		case !slices.Contains(kinds, l.Kind):
		case l.From == id:
			found = append(found, l.To)
		default:
			found = append(found, l.From)
		}
	}
	slices.Sort(found)
	return Known(found), nil
}
