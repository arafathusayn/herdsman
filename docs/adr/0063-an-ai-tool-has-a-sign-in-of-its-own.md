# 0063: An AI tool has a sign-in of its own

Status: accepted

## Context

An AI tool can read for a person over MCP, if the person lets it. [The authorization of MCP](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization) is OAuth 2.1: the person says yes in a browser, the browser takes a code to the tool, and the tool changes the code for tokens. The code passes through an address and through programs that do not belong to the Cloud. The tool is somebody else's program and keeps its tokens where nobody here can look.

This record is about the code and the tokens. It is not about the pages, the addresses that tools ask, or who registers a tool ([ADR 0065](0065-an-admin-registers-the-ai-tools.md)).

## Decision

**A yes makes a sign-in that belongs to the tool.** It is a family of tokens like that of a computer or a browser ([ADR 0049](0049-how-people-sign-in-to-the-cloud.md), [ADR 0061](0061-how-a-browser-signs-in-to-the-cloud.md)). So the end of somebody's access, a removal and a restore end it through the code that ends every other one.

**Only a session in a browser can say yes.** A terminal, another tool and a token for usage cannot. The session is checked again in the transaction that makes the code. The rights are asked in that transaction too, and who said yes is written down there.

**The day counts from the word of the provider.** The sign-in of the tool ends 24 hours after Google vouched for the person, and not 24 hours after the yes. A yes is no new proof of who somebody is.

**To sign out in the browser does not end the tool.** The two are separate sign-ins. A tool that stopped with each closed session would be of little use.

**A code counts once and for one minute.** The store has its SHA-256. Until it is used, the whole sign-in lasts no longer than the code, so nothing stays of a code that nobody uses.

**A code is bound to its request.** One hash covers the client, the address to go back to, the resource and the S256 challenge of PKCE. The tool has to send the same three and the verifier. The parts go in with their lengths, so letters cannot move from one to the next.

**A wrong request changes nothing.** The code stays good for the tool that it was made for. Otherwise a stranger could end sign-ins by guessing.

**A code or a renewal token that comes again after its use ends the sign-in.** Two have it then, and nobody can tell which is the thief. That holds whatever else the second request says, and a used code is known until the 24 hours are over.

**The tokens have kinds of their own.** One lets a tool read and the other renews it. No door for a computer or a browser takes them, and theirs takes no others. The way in that the rights look at comes from the kind in the store. A kind that is not known has no way in, and so no rights.

**A renewal names the client and the resource.** The sign-in keeps the resource that the person said yes to. Another client or another resource is refused, gets nothing and ends nothing. An access token is held against the resource too, each time it is used.

**At most five codes wait for one person.** A sixth yes is refused until one is used or a minute is over. So nobody can fill the store with codes, and another person is not held up.

**A person sees the tools that read for them, and can end each one.** Nobody else sees them, and nobody else can end one, a Platform Admin included. An id that belongs to somebody else and one that does not exist get the same answer. The end also closes the answers that are still open to that tool.

**All sign-ins of one tool can end at once.** That is for the removal of the tool itself, in the same transaction.

## What lost

- **To use the code up with every request that has it.** A thief without the verifier could then keep the tool out. It gains nothing, because the verifier cannot be guessed.
- **To give the tool the session of the browser.** It could do all that a person can do on a page.
- **24 hours from the yes.** With a yes at the end of a session of 8 hours, a tool would read for 32 hours after the last proof.
- **A signed token that the store does not know.** An end of access would not reach it.

## Consequences

People let a tool in again about once a day.

A tool that did not hear the answer to its code or its renewal, and asks again, loses its sign-in. The person has to say yes again.

When the store cannot write at the moment a stolen token comes back, the server refuses the sign-in from its memory and tries again to end it, as for a computer ([ADR 0049](0049-how-people-sign-in-to-the-cloud.md)). If the server stops before a try works, it says so as it stops, and the sign-in counts again after the next start until its 24 hours are over.

Whoever finds a used code, for example in a log, can end that sign-in on the same day. They cannot read anything with it.
