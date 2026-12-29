package access

import (
	"strings"
	"testing"
)

// decisions is the owner's list, written down by itself and not from rights.txt: for each
// action the answers for a Platform Admin, a Project Admin, a Project Member and the
// owner of the data, then who decided it. "chosen" was not said by the owner, and is what
// tells the least. Two evaluators can share a mistake; this list is what a person checks.
const decisions = `
person.read             + + + +  chosen: one sees oneself and the people in one's projects
person.end_access       + - - -  owner: an admin ends all sign-ins of a person without removing them
person.remove           + - - -  owner: somebody who leaves loses access at once
person.restore          + - - -  chosen: comes back without any role
person.purge            + - - -  owner: records stay until an admin deletes them
project.create          + - - -  owner: only Platform Admins create projects
project.read            + + + -  chosen: a person without a project learns of none
project.change          + - - -  chosen
project_admin.appoint   + - - -  owner: Platform Admins name the Project Admin
project_admin.remove    + - - -  owner: an action of its own
member.read             + + + +  chosen
member.add              + + - -  owner: Project Admins manage the members of their project
member.remove           + + - -  owner: Project Admins manage the members of their project
repository.read         + + + -  owner: repositories of others are never revealed
repository.add          + + - -  owner: the Project Admin adds repositories
repository.remove       + + - -  chosen
usage.send              - - - +  owner: everybody sends their own
usage.read              + s - +  owner: the person, Platform Admins, Project Admins for their project and time
usage.total             + s - +  owner: no totals for members but their own
usage.delete            + - - -  owner: records stay until an admin deletes them
task.read               - l l -  owner: only with own access, admins are no exception
task.change             - l l -  owner: the same for all content
task.history            - l l -  owner: only a version that the tool gives
task.feed               - l l -  owner: the same for all content
comment.add             - l l -  owner: the same for all content
comment.read            - l l -  owner: the same for all content
comment.change          - - - l  chosen: nobody changes the words of another person
task_list.read          + + + -  owner: Platform Admins see that a list is there and its state
task_list.link          + + - -  chosen: the Project Admin, like repositories
task_list.unlink        + + - -  chosen
connection.read         + - - +  chosen: that it is there, never the key
connection.make         - - - +  owner: each person with their own key
connection.remove       + - - +  chosen
access_key.read         - - - -  owner: keys are never shown
mcp_client.read         + - - -  chosen: which AI tools may ask
mcp_client.add          + - - -  chosen
mcp_client.remove       + - - -  chosen
mcp_grant.make          - - - +  chosen: each person for themselves, nobody for another
mcp_grant.read          - - - +  chosen: no admin learns who uses which AI tool
mcp_grant.end           - - - +  chosen: an admin ends the person's whole access
rights.read             + - - +  chosen: who is a Platform Admin
rights.explain          + - - -  owner: the reason is for an admin
platform_admin.grant    + - - -  chosen
platform_admin.revoke   + - - -  owner: the last one stays
audit.read              + - - -  chosen
audit.delete            - - - -  chosen
agent.start             - - - -  owner: a person starts the agent, never the task
`

func TestTheTableIsTheListOfDecisions(t *testing.T) {
	p := mustBuiltin(t)
	signs := map[string]string{yes: "+", no: "-", sinceRole: "s", withOwnAccess: "l"}
	seen := map[Action]bool{}
	for line := range strings.Lines(strings.TrimSpace(decisions)) {
		f := strings.Fields(line)
		r := p.row(Action(f[0]))
		if r == nil || seen[r.action] {
			t.Errorf("%s is unknown or there twice", f[0])
			continue
		}
		seen[r.action] = true
		got := strings.Join([]string{signs[r.platformAdmin], signs[r.projectAdmin], signs[r.projectMember], signs[r.owner]}, " ")
		if want := strings.Join(f[1:5], " "); got != want {
			t.Errorf("%s: the table says %s, and the decision is %s", r.action, got, want)
		}
		if !strings.HasPrefix(f[5], "owner:") && !strings.HasPrefix(f[5], "chosen") {
			t.Errorf("%s: nobody decided it", r.action)
		}
	}
	if len(seen) != len(allActions) {
		t.Errorf("%d decisions for %d actions", len(seen), len(allActions))
	}
}
