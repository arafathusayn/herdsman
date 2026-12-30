# Who may do what in Herdsman Cloud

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
| `mcp_client.read` | read | yes | – | – | – | command, web | – |
| `mcp_client.add` | write | yes | – | – | – | command, web | yes |
| `mcp_client.remove` | write | yes | – | – | – | command, web | yes |
| `mcp_grant.make` | write | – | – | – | yes | web | – |
| `mcp_grant.read` | read | – | – | – | yes | command, web | – |
| `mcp_grant.end` | write | – | – | – | yes | command, web | – |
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
