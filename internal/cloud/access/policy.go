// Package access decides who may do what in Herdsman Cloud.
//
// The rights are data, in rights.txt. This package loads them and answers with them: the
// answer is no unless a rule says yes, a "forbid" wins, and what cannot be decided is a
// no. Everything outside goes through a Guard, which reads who asks from the store in the
// transaction of the request, and nothing is kept from one question to the next.
package access

import (
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Action is one thing that somebody can do.
type Action string

// Every action. rights.txt must have each of them once.
const (
	PersonRead          Action = "person.read"
	PersonEndAccess     Action = "person.end_access"
	PersonRemove        Action = "person.remove"
	PersonRestore       Action = "person.restore"
	PersonPurge         Action = "person.purge"
	ProjectCreate       Action = "project.create"
	ProjectRead         Action = "project.read"
	ProjectChange       Action = "project.change"
	ProjectAdminAppoint Action = "project_admin.appoint"
	ProjectAdminRemove  Action = "project_admin.remove"
	MemberRead          Action = "member.read"
	MemberAdd           Action = "member.add"
	MemberRemove        Action = "member.remove"
	RepositoryRead      Action = "repository.read"
	RepositoryAdd       Action = "repository.add"
	RepositoryRemove    Action = "repository.remove"
	UsageSend           Action = "usage.send"
	UsageRead           Action = "usage.read"
	UsageTotal          Action = "usage.total"
	UsageDelete         Action = "usage.delete"
	TaskRead            Action = "task.read"
	TaskChange          Action = "task.change"
	TaskHistory         Action = "task.history"
	TaskFeed            Action = "task.feed"
	CommentAdd          Action = "comment.add"
	CommentRead         Action = "comment.read"
	CommentChange       Action = "comment.change"
	TaskListRead        Action = "task_list.read"
	TaskListLink        Action = "task_list.link"
	TaskListUnlink      Action = "task_list.unlink"
	ConnectionRead      Action = "connection.read"
	ConnectionMake      Action = "connection.make"
	ConnectionRemove    Action = "connection.remove"
	AccessKeyRead       Action = "access_key.read"
	MCPClientRead       Action = "mcp_client.read"
	MCPClientAdd        Action = "mcp_client.add"
	MCPClientRemove     Action = "mcp_client.remove"
	MCPGrantMake        Action = "mcp_grant.make"
	MCPGrantRead        Action = "mcp_grant.read"
	MCPGrantEnd         Action = "mcp_grant.end"
	RightsRead          Action = "rights.read"
	RightsExplain       Action = "rights.explain"
	PlatformAdminGrant  Action = "platform_admin.grant"
	PlatformAdminRevoke Action = "platform_admin.revoke"
	AuditRead           Action = "audit.read"
	AuditDelete         Action = "audit.delete"
	AgentStart          Action = "agent.start"
)

var allActions = []Action{
	PersonRead, PersonEndAccess, PersonRemove, PersonRestore, PersonPurge, ProjectCreate,
	ProjectRead, ProjectChange, ProjectAdminAppoint, ProjectAdminRemove, MemberRead, MemberAdd,
	MemberRemove, RepositoryRead, RepositoryAdd, RepositoryRemove, UsageSend, UsageRead,
	UsageTotal, UsageDelete, TaskRead, TaskChange, TaskHistory, TaskFeed,
	CommentAdd, CommentRead, CommentChange, TaskListRead, TaskListLink, TaskListUnlink,
	ConnectionRead, ConnectionMake, ConnectionRemove, AccessKeyRead, MCPClientRead, MCPClientAdd,
	MCPClientRemove, MCPGrantMake, MCPGrantRead, MCPGrantEnd, RightsRead, RightsExplain,
	PlatformAdminGrant, PlatformAdminRevoke, AuditRead, AuditDelete, AgentStart,
}

// Type is a kind of data.
type Type string

// Every type. rights.txt must have each of them once.
const (
	Person      Type = "person"
	Project     Type = "project"
	Membership  Type = "membership"
	Appointment Type = "appointment"
	Repository  Type = "repository"
	Usage       Type = "usage"
	Task        Type = "task"
	Comment     Type = "comment"
	Version     Type = "version"
	TaskList    Type = "task_list"
	// ProjectRepository and ProjectList are that a repository or a list is in one project.
	ProjectRepository Type = "project_repository"
	ProjectList       Type = "project_list"
	Connection        Type = "connection"
	AccessKey         Type = "access_key"
	// MCPClient is an AI tool that an admin registered, and MCPGrant is that one person let
	// it read for them.
	MCPClient Type = "mcp_client"
	MCPGrant  Type = "mcp_grant"
	Rights    Type = "rights"
	Audit     Type = "audit"
	Agent     Type = "agent"
)

var allTypes = []Type{
	Person, Project, Membership, Appointment, Repository, Usage, Task, Comment, Version, TaskList,
	ProjectRepository, ProjectList, Connection, AccessKey, MCPClient, MCPGrant, Rights, Audit, Agent,
}

// Channel is the way that a request came in. The server sets it from the address that was
// asked and the kind of token; a client cannot choose it.
type Channel string

const (
	// Command is the herdsman program with a session of the Cloud.
	Command Channel = "command"
	// Web is a browser with a session.
	Web Channel = "web"
	// MCP is an AI tool. It only reads.
	MCP Channel = "mcp"
	// UsageToken is the sign-in token that herdsman 1.0.0-rc.1 sends with its reports.
	UsageToken Channel = "usage-token"
)

var allChannels = []Channel{Command, Web, MCP, UsageToken}

// Kinds of actions. One of kind rights changes what somebody may do or see.
const (
	reads         = "read"
	writes        = "write"
	changesRights = "rights"
)

// Answers of a cell.
const (
	no  = "no"
	yes = "yes"
	// sinceRole is a yes for what is younger than the Project Admin's role.
	sinceRole = "since-role"
	// withOwnAccess is a yes in one of the projects, for somebody to whose own key the task
	// tool has given the item for this one answer.
	withOwnAccess = "with-own-access"
)

// Conditions of a forbid.
const (
	always            = "always"
	lastPlatformAdmin = "last-platform-admin"
)

// Fact is something that has to be known about a thing of a type.
type Fact string

// The facts have the names of the fields of a Resource.
const (
	FactOwner    Fact = "owner"
	FactProjects Fact = "projects"
	FactTime     Fact = "time"
	FactLink     Fact = "link"
	FactItem     Fact = "item"
)

type row struct {
	action                                            Action
	kind                                              string
	on                                                Type
	platformAdmin, projectAdmin, projectMember, owner string
	channels                                          []Channel
	receipt                                           bool
}

type forbid struct {
	name, when string
	actions    []Action
}

// Policy is a loaded table. It has no exported way to decide: that is what a Guard is for.
type Policy struct {
	needs   map[Type][]Fact
	rows    []row
	forbids []forbid
	// revision is different for every text of the table.
	revision [sha256.Size]byte
}

//go:embed rights.txt
var builtin string

// Builtin loads the rights that ship with the program. There are no others.
func Builtin() (*Policy, error) { return load(builtin) }

// ErrPolicy reports a table that cannot be used. A table is used whole or not at all.
var ErrPolicy = errors.New("access: the rights cannot be used")

// load reads a table. It refuses names that it does not know, anything named twice or
// left out, and rules that would break what the rest of the Cloud relies on.
func load(text string) (*Policy, error) {
	p := &Policy{needs: map[Type][]Fact{}, revision: sha256.Sum256([]byte(text))}
	for i, line := range strings.Split(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		var err error
		switch fields[0] {
		case "type":
			err = p.addType(fields[1:])
		case "action":
			err = p.addAction(fields[1:])
		case "forbid":
			err = p.addForbid(fields[1:])
		default:
			err = fmt.Errorf("unknown word %q", fields[0])
		}
		if err != nil {
			return nil, fmt.Errorf("%w: line %d: %w", ErrPolicy, i+1, err)
		}
	}
	if err := p.check(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrPolicy, err)
	}
	return p, nil
}

func (p *Policy) addType(f []string) error {
	if len(f) == 0 {
		return errors.New("a type without a name")
	}
	name := Type(f[0])
	if _, twice := p.needs[name]; twice {
		return fmt.Errorf("type %s is there twice", name)
	}
	if err := known("type", []Type{name}, allTypes); err != nil {
		return err
	}
	facts := []Fact{}
	for _, word := range f[1:] {
		facts = append(facts, Fact(word))
	}
	p.needs[name] = facts
	return known("fact", facts, []Fact{FactOwner, FactProjects, FactTime, FactLink, FactItem})
}

func (p *Policy) addAction(f []string) error {
	if len(f) != 9 {
		return fmt.Errorf("an action has 9 columns, not %d", len(f))
	}
	r := row{action: Action(f[0]), kind: f[1], on: Type(f[2]), platformAdmin: f[3], projectAdmin: f[4], projectMember: f[5], owner: f[6], receipt: f[8] == "receipt"}
	if f[7] != "-" {
		r.channels = list[Channel](f[7])
	}
	if p.row(r.action) != nil {
		return fmt.Errorf("action %s is there twice", r.action)
	}
	p.rows = append(p.rows, r)
	return errors.Join(
		known("action", []Action{r.action}, allActions),
		known("kind", []string{r.kind}, []string{reads, writes, changesRights}),
		known("type", []Type{r.on}, allTypes),
		known("answer for a platform admin", []string{r.platformAdmin}, []string{yes, no}),
		known("answer for a project admin", []string{r.projectAdmin}, []string{yes, no, sinceRole, withOwnAccess}),
		known("answer for a project member", []string{r.projectMember}, []string{yes, no, withOwnAccess}),
		known("answer for the owner", []string{r.owner}, []string{yes, no, withOwnAccess}),
		known("channel", r.channels, allChannels),
		known("receipt", f[8:], []string{"receipt", "-"}),
	)
}

func (p *Policy) addForbid(f []string) error {
	if len(f) != 3 {
		return fmt.Errorf("a forbid has 3 columns, not %d", len(f))
	}
	if slices.ContainsFunc(p.forbids, func(o forbid) bool { return o.name == f[0] }) {
		return fmt.Errorf("forbid %s is there twice", f[0])
	}
	n := forbid{name: f[0], when: f[1], actions: list[Action](f[2])}
	p.forbids = append(p.forbids, n)
	return errors.Join(
		known("condition", []string{n.when}, []string{always, lastPlatformAdmin}),
		known("action", n.actions, allActions),
	)
}

func list[T ~string](text string) []T {
	var out []T
	for part := range strings.SplitSeq(text, ",") {
		out = append(out, T(part))
	}
	return out
}

// known refuses a value that is not one of these, and one that is there twice.
func known[T ~string](what string, values, all []T) error {
	for i, v := range values {
		if !slices.Contains(all, v) {
			return fmt.Errorf("unknown %s %q", what, v)
		}
		if slices.Contains(values[:i], v) {
			return fmt.Errorf("%s %q is there twice", what, v)
		}
	}
	return nil
}

func (p *Policy) row(a Action) *row {
	if i := slices.IndexFunc(p.rows, func(r row) bool { return r.action == a }); i >= 0 {
		return &p.rows[i]
	}
	return nil
}

func (p *Policy) forbidden(a Action, when string) bool {
	return slices.ContainsFunc(p.forbids, func(f forbid) bool { return f.when == when && slices.Contains(f.actions, a) })
}

// check looks at the table as a whole.
func (p *Policy) check() error {
	for _, t := range allTypes {
		if _, ok := p.needs[t]; !ok {
			return fmt.Errorf("type %s is missing", t)
		}
	}
	for _, a := range allActions {
		r := p.row(a)
		if r == nil {
			return fmt.Errorf("action %s is missing", a)
		}
		if err := p.checkRow(*r); err != nil {
			return fmt.Errorf("%s: %w", a, err)
		}
	}
	return nil
}

// asksTool says whether a cell of the row needs the person's own access at the task tool.
func asksTool(r row) bool {
	return slices.Contains([]string{r.projectAdmin, r.projectMember, r.owner}, withOwnAccess)
}

// NeedsReceipt says whether an action is a change that must not be undone by going back to
// a copy of the database: of rights, an end of access, a removal or a deletion.
func (p *Policy) NeedsReceipt(a Action) bool {
	r := p.row(a)
	return r != nil && r.receipt
}

// Known says whether an action is in the table.
func (p *Policy) Known(action string) bool { return p.row(Action(action)) != nil }

// Changes says whether an action makes a change. One that is not in the table does not.
func (p *Policy) Changes(action string) bool {
	r := p.row(Action(action))
	return r != nil && r.kind != reads
}

// ForLastAdmin says whether a decision refused an action because the Cloud would have no
// Platform Admin after it. It is not for everybody to know.
func (p *Policy) ForLastAdmin(d Decision) bool {
	return !d.Allow && slices.ContainsFunc(p.forbids, func(f forbid) bool { return f.when == lastPlatformAdmin && f.name == d.Rule })
}

func (p *Policy) checkRow(r row) error {
	lacks := func(fact Fact, asks bool) bool { return asks && !slices.Contains(p.needs[r.on], fact) }
	never, usageToken := p.forbidden(r.action, always), slices.Contains(r.channels, UsageToken)
	switch {
	case lacks(FactOwner, r.owner != no || p.forbidden(r.action, lastPlatformAdmin)):
		return fmt.Errorf("asks for the owner, which a %s does not have", r.on)
	case lacks(FactProjects, r.projectAdmin != no || r.projectMember != no || r.owner == withOwnAccess):
		return fmt.Errorf("asks for the projects, which a %s does not have", r.on)
	case lacks(FactTime, r.projectAdmin == sinceRole):
		return fmt.Errorf("asks for the time, which a %s does not have", r.on)
	case lacks(FactItem, asksTool(r)):
		return fmt.Errorf("asks for the item, which a %s does not have", r.on)
	case r.projectMember != no && r.projectAdmin != r.projectMember:
		// Otherwise somebody would gain by losing the role of an admin.
		return errors.New("a project admin has not the answer of a project member")
	case r.owner == withOwnAccess && r.projectMember != no:
		return errors.New("the owner gets what they already have as a member")
	case r.owner == withOwnAccess && r.kind == reads:
		return errors.New("a list cannot ask for the owner and their access at once")
	case r.kind == changesRights && (r.projectMember != no || r.owner != no):
		return errors.New("only admins change rights")
	case r.receipt && r.kind == reads || !r.receipt && r.kind == changesRights:
		return errors.New("a change of rights leaves a receipt, and reading leaves none")
	case r.kind == reads && p.forbidden(r.action, lastPlatformAdmin):
		return errors.New("a list cannot ask for the last platform admin")
	case r.kind != reads && slices.Contains(r.channels, MCP):
		return errors.New("MCP only reads")
	case usageToken != (r.action == UsageSend):
		return errors.New("a usage token sends usage and does nothing else")
	case never != (len(r.channels) == 0):
		return errors.New("an action has no channel exactly when it is always forbidden")
	case never && (r.platformAdmin != no || r.projectAdmin != no || r.projectMember != no || r.owner != no):
		return errors.New("is always forbidden, and a cell says yes")
	}
	return nil
}
