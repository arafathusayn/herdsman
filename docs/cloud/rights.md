# Who may do what in Herdsman Cloud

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
| `person.read` | read | yes | yes | yes | yes | command, web, MCP | – |
| `person.end_access` | write | yes | – | – | – | command, web | yes |
| `person.remove` | rights | yes | – | – | – | command, web | yes |
| `person.restore` | rights | yes | – | – | – | command, web | yes |
| `person.purge` | rights | yes | – | – | – | command, web | yes |
| `project.create` | rights | yes | – | – | – | command, web | yes |
| `project.read` | read | yes | yes | yes | – | command, web, MCP | – |
| `project.change` | write | yes | – | – | – | command, web | – |
| `project_admin.appoint` | rights | yes | – | – | – | command, web | yes |
| `project_admin.remove` | rights | yes | – | – | – | command, web | yes |
| `member.read` | read | yes | yes | yes | yes | command, web, MCP | – |
| `member.add` | rights | yes | yes | – | – | command, web | yes |
| `member.remove` | rights | yes | yes | – | – | command, web | yes |
| `repository.read` | read | yes | yes | yes | – | command, web, MCP | – |
| `repository.add` | rights | yes | yes | – | – | command, web | yes |
| `repository.remove` | rights | yes | yes | – | – | command, web | yes |
| `usage.send` | write | – | – | – | yes | command, usage token | – |
| `usage.read` | read | yes | since the role | – | yes | command, web, MCP | – |
| `usage.total` | read | yes | since the role | – | yes | command, web, MCP | – |
| `usage.delete` | write | yes | – | – | – | command, web | yes |
| `task.read` | read | – | with own access | with own access | – | command, web | – |
| `task.change` | write | – | with own access | with own access | – | command, web | – |
| `task.history` | read | – | with own access | with own access | – | command, web | – |
| `task.feed` | read | – | with own access | with own access | – | command, web | – |
| `comment.add` | write | – | with own access | with own access | – | command, web | – |
| `comment.read` | read | – | with own access | with own access | – | command, web | – |
| `comment.change` | write | – | – | – | with own access | command, web | – |
| `task_list.read` | read | yes | yes | yes | – | command, web | – |
| `task_list.link` | rights | yes | yes | – | – | command, web | yes |
| `task_list.unlink` | rights | yes | yes | – | – | command, web | yes |
| `connection.read` | read | yes | – | – | yes | command, web | – |
| `connection.make` | write | – | – | – | yes | command | – |
| `connection.remove` | write | yes | – | – | yes | command, web | – |
| `access_key.read` | read | – | – | – | – | – | – |
| `rights.read` | read | yes | – | – | yes | command, web | – |
| `rights.explain` | read | yes | – | – | – | command, web | – |
| `platform_admin.grant` | rights | yes | – | – | – | command, web | yes |
| `platform_admin.revoke` | rights | yes | – | – | – | command, web | yes |
| `audit.read` | read | yes | – | – | – | command, web | – |
| `audit.delete` | write | – | – | – | – | – | – |
| `agent.start` | write | – | – | – | – | – | – |

## What is forbidden

- Always, for everybody: `access_key.read`, `audit.delete`, `agent.start`.
- When it is about the only Platform Admin who has access: `person.remove`, `person.purge`, `platform_admin.revoke`.
