# 0049: How people sign in to the Cloud

Status: accepted

## Context

A Cloud belongs to one organisation, and its people have Google Workspace accounts. Usage reports already carry a Google ID token. Such a token names the client that asked for it, not the server that it is meant for. A server that gets one can pass it on to another server of the same client. Google also does not say when an account ends, and an ID token cannot be called back.

## Decision

**A person is an issuer and a subject.** Google's two spellings of its issuer become one before anything else looks at them. The email is only shown.

**A sign-in is an exchange.** The Cloud gives a challenge for 5 minutes. The computer signs in at Google with a nonce made of the Cloud's address and that challenge, and sends the ID token once. The Cloud makes the nonce from the address in its own settings. A token that was fetched for another address does not fit. The challenge is used up in the transaction that makes the session. It carries its own time and a code of the running process, so only used ones are stored.

**The Cloud's own tokens are random texts.** The store has their SHA-256. An access token lives 5 minutes. A renewal token works once, and a second use ends all tokens of that sign-in.

**Everything ends at the mark**, 24 hours after Google last vouched for the person. A new ID token of the same person and client moves it, together with a live renewal token. It has to be newer than the last one and at most 5 minutes old.

**The ID token of a usage report only adds usage.** It makes no session and no admin.

**An admin can end somebody's access, remove them, or purge them.** Each request reads the stored state, so an end counts from the next request on. A request that began before asks once more in the transaction that writes its result. Open answers are cut. A removed person stays as a row, and that row refuses them. A restore of a backup ends the access of everybody.

An end is compared with the time of the challenge at a sign-in, which is our own clock. A usage report has only Google's time, so its token counts when it is at least a minute younger than the end.

`internal/cloud/people` has these rules and names what it needs: the check of a token, the store, the rights and the waiting work. `peopletest.Contract` is what every store has to pass. `internal/cloud/adapter/googleid` checks Google's tokens. The check of the signature is in `internal/idtoken`, which the daemon's sign-in uses too. What a token has to say stays apart: the daemon takes any provider, one spelling, and `email_verified` only as a boolean.

## What lost

- **The ID token at each request.** It could not be called back, and any server that got it could use it.
- **An authorization server of the Cloud now.** Only other programs need it. It can take the place of the exchange later without a change to people, ends or the mark.
- **Tokens with a signature of the Cloud.** They would need no look at the store, but then an end would not count at once.
- **A new answer for a renewal whose answer was lost.** A thief could ask for it as well. The person signs in again.

## Consequences

A computer that slept past the mark needs a sign-in in the browser. So does one with a sign-in that a restart of the Cloud interrupted.

When Google cannot be reached, known keys count for 6 more hours, and nobody's mark moves. An unknown key leads to one fetch a minute at most, so a new key of Google can be refused for up to a minute.

Two processes on one store would not accept each other's challenges, and one would not cut the open answers of the other. The Cloud runs as one process.

A usage report that comes within a minute after a sign-out everywhere is refused until the computer has a newer token.
