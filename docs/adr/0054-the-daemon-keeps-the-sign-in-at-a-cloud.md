# 0054: The daemon keeps the sign-in at a Cloud

Status: accepted

## Context

[ADR 0051](0051-the-contract-of-the-cloud.md) says that the daemon is the only owner of a session at a Cloud. The daemon already signs people in at Google for usage reports, with a port for the browser's answer and the system's keychain. A Cloud is a beta that most installations will never use.

## Decision

**A package of its own with ports.** `internal/cloudlink` has the rules and imports the SDK only. The provider, the keychain and the note are ports that the daemon joins with what `herdsman auth` uses: the same sign-in in the browser, now with a nonce that is given to it, and the same keychain under other names. Guards keep it that way, and refuse the SDK's client of a Cloud everywhere else in the program.

**Nothing before a sign-in.** A small file in the daemon's folder, `cloud.json`, says at which Cloud somebody signed in. Without it the daemon opens no connection, asks the keychain nothing and starts nothing. The upkeep has no timer of its own: it hangs on the daemon's heartbeat and returns at once. The file has a random id of the computer and an address, no person and no secret.

**The note goes first.** It is written before the session goes to the keychain and changed after the session has left it, so nothing can lie there that nobody looks for. A sign-out that is not finished is in it too, and the next daemon goes on with it.

**Session and grant are one item.** The keychain has one item for a Cloud, with the session and with Google's grant for new proofs. So there is never the session of one person with the grant of another. A renewal that runs beside a sign-in keeps the account of before.

**One Cloud and one person at a time.** A sign-in at another Cloud is refused until the person signs out. When somebody else is signed in, the daemon says who, and changes nothing until the command comes back with the person's yes from a terminal. Whoever was signed in stays so until the new session is kept. The SDK then ends the old one at the Cloud.

**Google alone.** The Cloud names its client and its domain. A Cloud that names another provider gets nobody, because it could send people to a page of its own.

**Another day in time.** 12 hours before the end the daemon gets a new proof with Google's grant and gives it to the Cloud. After a trouble it waits, for a minute at first and 15 at most. When Google refuses for good, the session goes on to its end, and the person signs in again. So does the person of a computer that slept through it.

**A sign-out does not tell Google.** Google would end every sign-in of that person with the same client, those for usage reports and those on other computers too. The grant is deleted from the keychain instead.

**The service is a beta beside the stable ones.** `herdsman.daemon.v1beta1.CloudLinkService` is in `proto/beta.binpb`. It returns no token. A browser cannot call it, and agents get no tool for it.

## What lost

- **The daemon's database for the note.** It would need a new schema, and an older herdsman refuses a database with one. A beta would take the way back from everybody.
- **A second look at the keychain at every start.** It can show the person a question, also to those who never heard of a Cloud.
- **An option to replace somebody without a question.** `herdsman cloud logout` does the same in the open.
- **`identity.Account` for this too.** It keeps a grant and an ID token of its own. Here the session is what counts, and the two would have to change in one step.

## Consequences

A sign-in needs the daemon to run and a keychain that works.

`herdsman auth logout` tells Google, so it also ends the daemon's way to new proofs for a Cloud when both use one client. The session then goes on to its end.

Every program that runs as the person can ask the daemon who is signed in, and can sign them out, as with `herdsman auth`.
