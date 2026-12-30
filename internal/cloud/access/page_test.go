package access

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "write docs/cloud/rights.md from the table")

const page = "../../../docs/cloud/rights.md"

func TestTheRightsPageIsCurrent(t *testing.T) {
	want := rightsPage(mustBuiltin(t))
	if *update {
		if err := os.WriteFile(page, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(page)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Error("docs/cloud/rights.md is not what rights.txt says; run: go test ./internal/cloud/access -run RightsPage -update")
	}
}

func rightsPage(p *Policy) string {
	var b strings.Builder
	b.WriteString(`# Who may do what in Herdsman Cloud

<!-- Written from internal/cloud/access/rights.txt by its tests. Do not edit. -->

These are the rules for Herdsman Cloud. Its server goes by them. Tasks, and connections to task tools, are not in it yet. [More about how they are checked](rights-detail.md).

- The answer is no unless a cell says yes, and a rule that forbids wins.
- **Platform Admin** holds everywhere. **Project Admin** and **Project Member** hold in their own projects only. **Own** is data about the person, or made by them.
- **Since the role**: for work that began after the person became Project Admin, in their present term.
- **With own access**: while the person is in the project, and the task tool has just given this very item to their own key. It counts for one answer. Admins are no exception.
- A total covers exactly the usage that the person could read one by one. So a member gets a total of their own and none of a project.
- What does not exist and what one may not have give the same reply.
- "MCP" is an AI tool. "Usage token" is what herdsman 1.0.0-rc.1 sends with its reports.
- Kind "rights" changes what somebody may do or see. **Receipt** marks what must not be undone by going back to a copy of the database.

| Action | Kind | Platform Admin | Project Admin | Project Member | Own | Over | Receipt |
| --- | --- | --- | --- | --- | --- | --- | --- |
`)
	words := map[string]string{yes: "yes", no: "–", sinceRole: "since the role", withOwnAccess: "with own access"}
	for _, r := range p.rows {
		var over []string
		for _, ch := range r.channels {
			over = append(over, map[Channel]string{Command: "command", Web: "web", MCP: "MCP", UsageToken: "usage token"}[ch])
		}
		if len(over) == 0 {
			over = []string{"–"}
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s | %s | %s | %s |\n", r.action, r.kind,
			words[r.platformAdmin], words[r.projectAdmin], words[r.projectMember], words[r.owner], strings.Join(over, ", "), map[bool]string{true: "yes", false: "–"}[r.receipt])
	}
	b.WriteString("\n## What is forbidden\n\n")
	when := map[string]string{always: "Always, for everybody", lastPlatformAdmin: "When it is about the only Platform Admin who has access"}
	for _, f := range p.forbids {
		var actions []string
		for _, a := range f.actions {
			actions = append(actions, "`"+string(a)+"`")
		}
		fmt.Fprintf(&b, "- %s: %s.\n", when[f.when], strings.Join(actions, ", "))
	}
	return b.String()
}
