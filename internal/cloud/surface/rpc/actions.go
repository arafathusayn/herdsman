// Package rpc is where the calls of the Cloud's contract come in.
package rpc

// Actions names what a caller has to be allowed for each call, as in the table of rights.
// The first action opens the call. A further one lets more into the answer, and without
// it that part is missing. A call without an action works before anybody is signed in.
//
// A call that is not here is not served.
var Actions = map[string][]string{
	"DiscoveryService/Describe": {},

	// What these take is the proof itself: a challenge, a token of the identity provider
	// or a renewal token.
	"SessionService/BeginSignIn": {},
	"SessionService/Exchange":    {},
	"SessionService/Renew":       {},
	"SessionService/Extend":      {},
	"SessionService/SignOut":     {},
	// Who they are, and whether they are a Platform Admin, as in ListPeople.
	"SessionService/WhoAmI": {"person.read", "rights.read"},

	// Who is a Platform Admin is asked for each person, and left out where it is refused.
	"PeopleService/ListPeople":          {"person.read", "rights.read"},
	"PeopleService/GrantPlatformAdmin":  {"platform_admin.grant"},
	"PeopleService/RevokePlatformAdmin": {"platform_admin.revoke"},
	"PeopleService/EndAccess":           {"person.end_access"},
	"PeopleService/RemovePerson":        {"person.remove"},
	"PeopleService/PurgePerson":         {"person.purge"},
	"PeopleService/TakeBackPerson":      {"person.restore"},

	"ProjectService/CreateProject":       {"project.create"},
	"ProjectService/RenameProject":       {"project.change"},
	"ProjectService/ListProjects":        {"project.read"},
	"ProjectService/ListMembers":         {"member.read", "person.read"},
	"ProjectService/AddMember":           {"member.add"},
	"ProjectService/RemoveMember":        {"member.remove"},
	"ProjectService/AppointProjectAdmin": {"project_admin.appoint"},
	"ProjectService/DismissProjectAdmin": {"project_admin.remove"},
	"ProjectService/ListRepositories":    {"repository.read"},
	"ProjectService/AddRepository":       {"repository.add"},
	"ProjectService/RemoveRepository":    {"repository.remove"},
	// Only of projects that the caller is a member of. The right alone lets a Platform
	// Admin see more than that.
	"ProjectService/ListMyRepositories": {"repository.read", "project.read"},

	// The rights give the first millisecond that a Project Admin may see. The filter of the
	// usage rules and ProjectTotal.since_ms want the one before it: the start of the term.
	"UsageService/ListPeopleUsage":    {"usage.read", "usage.total"},
	"UsageService/ListProjectUsage":   {"usage.read", "usage.total"},
	"UsageService/SendProjectRecords": {"usage.send"},

	"McpClientService/ListMcpClients":  {"mcp_client.read"},
	"McpClientService/AddMcpClient":    {"mcp_client.add"},
	"McpClientService/RemoveMcpClient": {"mcp_client.remove"},
}
