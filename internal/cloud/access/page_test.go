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

These are the rules for Herdsman Cloud. No released command serves them.

- The answer is no unless a cell says yes. A rule that forbids wins over every yes.
- **Platform Admin** holds everywhere. **Project Admin** and **Project Member** hold for data in their own projects only. For a foreign project the answer is no.
- **Own** is data about the person, or made by them.
- Somebody who has signed in and is in no project has only the column "Own". Somebody who was removed, or is not signed in, has nothing.
- **Since the role** is a yes for records of work that began when the person was already Project Admin, in their present term.
- **With own access** is a yes for as long as the person is in the project, and the task tool gives this very item to their own key. The tool is asked for every answer that shows something, each page of a list and each part of a feed included, and what it said is not kept for the next. A comment and an older version have to be given themselves. Admins are no exception. They see that a list is there and how it is doing.
- Usage that names no project is seen by its owner and by Platform Admins only.
- A total covers exactly the usage that the person could read one by one. A member gets a total of their own usage and none of a project, because two totals that differ by one person show that person. A Project Admin's total leaves out what is older than the role. The page says "since you run this project" with every such total, whether something was left out or not.
- "MCP" is an AI tool, which only reads. "Usage token" is the sign-in token that herdsman 1.0.0-rc.1 sends with its reports: it can send usage, and nothing else.
- Something that does not exist and something that one may not have give the same reply. The rule that refused is in the audit, which Platform Admins read.

The kind "rights" marks what changes who may do or see something. **Receipt** marks what must not be undone by going back to a copy of the database.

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
