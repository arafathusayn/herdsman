package access

import "slices"

// asked is one question in plain facts. The oracle answers it from the owner's words. It
// shares nothing with the evaluator and reads nothing from rights.txt.
type asked struct {
	// signedIn: with a sign-in that nobody has ended.
	signedIn, removed, platformAdmin bool
	// Of the projects that the thing is in:
	runsOne, inOne bool
	// duringRole: it came into being after the person began to run one of them. In the same
	// millisecond is not after.
	duringRole bool
	own        bool
	// given: for this answer, the tool gave this very item to a key that the person has now.
	given bool
	// lastAdmin: the thing is about the only Platform Admin who has access.
	lastAdmin bool
	unknown   bool // something that has to be known about the thing is not
	ch        Channel
}

// oracle is the second evaluator: what the owner decided, one sentence for each action.
func oracle(a Action, q asked) bool {
	if !q.signedIn || q.removed || q.unknown {
		return false
	}
	people := q.ch == Command || q.ch == Web
	withMCP := people || q.ch == MCP
	inProject := q.runsOne || q.inOne
	switch a {
	// Nobody at all: a key that is stored, the audit, and starting an agent.
	case AccessKeyRead, AuditDelete, AgentStart:
		return false
	// One sees oneself and the people of the projects that one is in.
	case PersonRead, MemberRead:
		return withMCP && (inProject || q.own || q.platformAdmin)
	// One sees the projects that one is in, and their repositories.
	case ProjectRead, RepositoryRead:
		return withMCP && (inProject || q.platformAdmin)
	// A Platform Admin runs the platform, and one of them always stays.
	case PersonRemove, PersonPurge, PlatformAdminRevoke:
		return people && q.platformAdmin && !q.lastAdmin
	case PersonEndAccess, PersonRestore, PlatformAdminGrant, ProjectCreate, ProjectChange, ProjectAdminAppoint, ProjectAdminRemove,
		UsageDelete, AuditRead, RightsExplain:
		return people && q.platformAdmin
	// A Project Admin manages people, repositories and lists of the own project.
	case MemberAdd, MemberRemove, RepositoryAdd, RepositoryRemove, TaskListLink, TaskListUnlink:
		return people && (q.platformAdmin || q.runsOne)
	// Everybody sends their own usage and nobody else's, also with the old token.
	case UsageSend:
		return q.own && (q.ch == Command || q.ch == UsageToken)
	// Usage: oneself, Platform Admins, and Project Admins for work in their projects since
	// they run them. A total covers the same rows, so a member has one of their own only.
	case UsageRead, UsageTotal:
		return withMCP && (q.own || q.platformAdmin || q.runsOne && q.duringRole)
	// What a task says is for who is in the project and gets that very item from the tool
	// with their own key. Admins are no exception, and an AI tool does not get it.
	case TaskRead, TaskChange, TaskFeed, CommentAdd, CommentRead:
		return people && inProject && q.given
	case CommentChange:
		return people && inProject && q.given && q.own
	// An older version only when the tool gives that very version.
	case TaskHistory:
		return people && inProject && q.given
	// That a list is there, and how it is doing, is for everybody in the project.
	case TaskListRead:
		return people && (inProject || q.platformAdmin)
	// A connection belongs to one person. A Platform Admin sees it and can end it. It is
	// made with the command, where the key is typed.
	case ConnectionMake:
		return q.ch == Command && q.own
	// A Platform Admin says which AI tools may ask. Whether one gets access is for the person
	// alone, with a click in a browser, and no admin learns of it.
	case MCPClientRead, MCPClientAdd, MCPClientRemove:
		return people && q.platformAdmin
	case MCPGrantMake:
		return q.ch == Web && q.own
	case MCPGrantRead, MCPGrantEnd:
		return people && q.own
	case ConnectionRead, ConnectionRemove, RightsRead:
		return people && (q.own || q.platformAdmin)
	}
	return false
}

// typeOf is the oracle's own idea of what each action is about, and needsOf of what has to
// be known about each type.
func typeOf(a Action) Type {
	switch a {
	case PersonRead, PersonEndAccess, PersonRemove, PersonRestore, PersonPurge:
		return Person
	case ProjectCreate, ProjectRead, ProjectChange:
		return Project
	case RepositoryAdd, RepositoryRemove:
		return ProjectRepository
	case TaskListLink, TaskListUnlink:
		return ProjectList
	case ProjectAdminAppoint, ProjectAdminRemove:
		return Appointment
	case MemberRead, MemberAdd, MemberRemove:
		return Membership
	case RepositoryRead:
		return Repository
	case UsageSend, UsageRead, UsageTotal, UsageDelete:
		return Usage
	case TaskRead, TaskChange, TaskFeed, CommentAdd:
		return Task
	case TaskHistory:
		return Version
	case CommentRead, CommentChange:
		return Comment
	case TaskListRead:
		return TaskList
	case ConnectionRead, ConnectionMake, ConnectionRemove:
		return Connection
	case AccessKeyRead:
		return AccessKey
	case MCPClientRead, MCPClientAdd, MCPClientRemove:
		return MCPClient
	case MCPGrantMake, MCPGrantRead, MCPGrantEnd:
		return MCPGrant
	case RightsRead, RightsExplain, PlatformAdminGrant, PlatformAdminRevoke:
		return Rights
	case AuditRead, AuditDelete:
		return Audit
	}
	return Agent
}

func needsOf(t Type) (owner, projects, time, link, item bool) {
	switch t {
	case Person:
		return true, true, false, false, false
	case Membership, Appointment:
		return true, true, false, true, false
	case Comment:
		return true, true, false, false, true
	case Task, Version:
		return false, true, false, false, true
	case Usage:
		return true, true, true, false, false
	case Project, Repository, TaskList:
		return false, true, false, false, false
	case ProjectRepository, ProjectList:
		return false, true, false, true, false
	case MCPGrant:
		return true, false, false, false, false
	case Connection, Rights:
		return true, false, false, true, false
	}
	return false, false, false, false, false
}

// ask turns a subject and a resource into plain facts, without the evaluator's helpers.
func ask(s subject, a Action, res Resource, ch Channel, last bool, given []Given) asked {
	owner, projects, time, link, item := needsOf(typeOf(a))
	q := asked{
		signedIn: s.id != "" && !s.ended, removed: s.removed, platformAdmin: s.platformAdmin, ch: ch, lastAdmin: last,
		own: owner && res.Owner.value == s.id,
		unknown: res.Type != typeOf(a) || owner && !res.Owner.known || projects && !res.Projects.known ||
			time && !res.Time.known || link && !res.Link.known || item && !res.Item.known,
	}
	for _, answer := range given {
		generation, connected := s.connections[answer.Account]
		q.given = q.given || item && connected && generation == answer.Generation && answer.Items[res.Item.value]
	}
	if projects {
		for project, since := range s.admin {
			if slices.Contains(res.Projects.value, project) {
				q.runsOne = true
				q.duringRole = q.duringRole || res.Time.value > since
			}
		}
		for project := range s.member {
			q.inOne = q.inOne || slices.Contains(res.Projects.value, project)
		}
	}
	return q
}
