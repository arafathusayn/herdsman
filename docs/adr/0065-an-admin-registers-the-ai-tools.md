# 0065: An admin registers the AI tools

Status: accepted

## Context

An AI tool that wants to read at the Cloud is a client of OAuth 2.1. It says who it is, and where the person's browser has to take the code ([ADR 0063](0063-an-ai-tool-has-a-sign-in-of-its-own.md)). If anybody could say so, a stranger could name a tool as they like and have the code sent to themselves.

## Decision

**Only a Platform Admin registers a tool,** with a name and up to 10 addresses. It is a public client: it has no secret, because a program on somebody's computer cannot keep one. To be registered gives a tool nothing. Each person decides for themselves whether it reads for them.

**An address is compared letter by letter.** It is taken in one spelling only, and nothing is repaired. A user name, a fragment, a dot segment, a backslash, a control character and an escape for one of these are refused, at the registration and again in each request.

**There are three kinds of address.** `https` with a name in small letters or an IPv4 address, and a port if it needs one. `http://127.0.0.1`, where the port alone is free, because a program gets one from the system at each start ([RFC 8252, 7.3](https://www.rfc-editor.org/rfc/rfc8252#section-7.3)). And `http://localhost` with a port that was registered, because several tools know no other way. `localhost` can mean another program than the one that asked. A code that reaches it is of no use there without the verifier of PKCE. An IPv6 address is refused, `[::1]` too. An address has at most 500 bytes.

**No two tools have the same name.** People see it when they are asked.

**Each registration has a new id.** Whoever let the old one in has said nothing about the new one.

**A removal ends the tool for everybody.** The tool, the codes that wait, the tokens and the answers that are under way end in one transaction with the audit and the receipt.

**A receipt has the id and no text.** When a restore does an addition again, the tool is there without a name and without addresses. Nobody can let it in. An admin removes it and registers it again. When a restore does a removal again, the tool and its sign-ins go. Every other sign-in of a tool ends too, because a restore begins a new epoch.

## What lost

- **Dynamic registration ([RFC 7591](https://www.rfc-editor.org/rfc/rfc7591)).** Anybody could fill the store and choose a name that people trust.
- **To fetch the description of a client from its address.** The server would ask addresses that a stranger names.
- **A free port for `localhost` too.** With a fixed one, fewer programs can be meant.
- **To repair an address, such as a capital letter in the host.** Two programs that repair in different ways see two places in one text.

## Consequences

An admin has to do something before the first person can use a tool.

A tool that asks with another path or query than before stops until an admin registers that address. There is no command to change a tool. An admin removes it and adds it again, and people have to allow it anew.
