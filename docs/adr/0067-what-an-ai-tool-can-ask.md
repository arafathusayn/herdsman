# 0067: What an AI tool can ask, and how

Status: accepted

## Context

A person can let an AI tool in ([ADR 0066](0066-how-a-person-lets-an-ai-tool-in.md)), and the tool then has a token that is good for reading alone ([ADR 0063](0063-an-ai-tool-has-a-sign-in-of-its-own.md)). This record is about the address where it reads. AI tools speak MCP, the Model Context Protocol. Its revision [2026-07-28](https://modelcontextprotocol.io/specification/2026-07-28) puts all that a server has to know into each request. The one before, [2025-11-25](https://modelcontextprotocol.io/specification/2025-11-25), begins with a call that agrees on the version. Both are in use.

## Decision

**It is off.** `herdsman cloud serve --mcp` switches it on, together with the pages where a person lets a tool in. It needs `--web-client-file`. Without the option none of these addresses is there.

**One address, one method.** A tool sends each request as a `POST` to `/mcp` and gets one JSON answer. There is no stream, no session and nothing that the server remembers between two requests. `GET` and `DELETE` get a `405`.

**Two tools, and both read.** `list_people` and `list_projects` give ids, names and email addresses, in pages. They call the same use cases as the commands. These see from the token that a tool asks, so the table of rights decides for it, row by row. The mark of a page is good for one person, one list and one kind of caller.

**It says less than the commands.** Who is an admin is left out, because the table gives tools no right to read that. The role that the person has in a project is left out too, because a tool that only reads has no use for it. More can be added later without breaking a tool; taking it away would.

**The guard has a rule for tools.** It takes only a token that a person gave a tool for this address. It takes no cookie, and refuses a request from the page of another site. It does not start with a route that could change something. When it says no, it names the address of the document that tells where a token comes from. That address comes from the settings, never from the request.

**Both revisions are read strictly.** A name that is there twice, or in other letters, makes a request wrong. In the newer revision the headers have to say what the body says. A proxy may have let the request through for its headers, and the two must not mean different things. What a tool only tells, without wanting an answer, is taken and does nothing.

**What the caller can put right is in the result of the tool,** because a program shows only that to its model. The text never repeats what was sent, and a trouble inside gives no reason away.

**Each person has a limit** for all their tools together.

**The tools are told that names are data.** This is a request and no protection.

## What lost

- **A library for MCP.** The part that is needed is small, and a new dependency in the way of every token is not.
- **Only the newest revision.** Many tools speak the one before.
- **Streams and sessions.** Nothing here takes long, and a session would be one more thing to steal.
- **To search names for orders.** Nobody can tell such a name from a good one. A filter would only look like a protection.

## Consequences

What a tool has read stays with it. An end stops what comes later.

Whoever may name a project can write to every tool that reads it. The guide says so.

The Cloud was tested with a small tool of its own, not with the test suite of the protocol. So nothing says that it conforms.
