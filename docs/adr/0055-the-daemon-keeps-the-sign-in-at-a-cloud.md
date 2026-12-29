# 0055: The daemon keeps the sign-in at a Cloud

Status: accepted

## Context

[ADR 0051](0051-the-contract-of-the-cloud.md) says that the daemon is the only owner of a session at a Cloud. The daemon already signs people in at Google for usage reports, with a port for the browser's answer and the system's keychain. A Cloud is a beta that most installations will never use.

A sign-in changes three places that can each fail or stand still: the Cloud, the keychain and a file. The daemon can end between any two of them. Whatever happens, no session may stay that nobody knows of, nobody may get the session of somebody else, and nobody may be signed out by a request that was about somebody else.

## Decision

**A package of its own with ports.** `internal/cloudlink` has the rules and imports the SDK only. The provider, the keychain and the note are ports that the daemon joins with what `herdsman auth` uses: the same sign-in in the browser, now with a nonce that is given to it, and the same keychain under other names. Guards keep it that way, and refuse the SDK's client of a Cloud everywhere else in the program.

**Nothing before a sign-in.** A small file in the daemon's folder, `cloud.json`, is the note. Without it the daemon opens no connection, asks the keychain nothing and starts nothing. The upkeep has no timer of its own: it hangs on the daemon's heartbeat and returns at once. The note has a random id of the computer, an address and random ids of sign-ins, no person and no secret.

**Each sign-in has an id, an item in the keychain and a client of its own.** The item has the session and Google's grant for new proofs, so there is never the session of one person with the grant of another. No sign-in writes over the item of another. Within one sign-in each write is newer than the one before it, so a write that failed is good either way, and it is tried again soon.

**The note decides which sign-in counts.** It names one that counts, and those that still have to be ended. It is written as a whole or not at all, and each change is one write:

1. A new sign-in is written among those to be ended before the Cloud makes a session for it.
2. The session goes to the keychain and is read back.
3. The note names it as the one that counts, and puts the one of before among those to be ended. The daemon looks a last time whether the person still wants it when the new file is ready, directly before it takes the place of the old one. This look ends the cancelling, and the sign-in counts when the new file has taken the place.

A sign-out is the third step the other way round. So it is done here at once, whatever else is under way, and it is about whoever was signed in when it was asked for. The id of the sign-in that counts is also what an answer of `whoami` is compared with before it is given.

**One way to end a sign-in.** The item is reduced to what a sign-out needs, the Cloud is told, the item is deleted, and then the id leaves the note. That is so after a sign-out, after a later sign-in, and after a sign-in that failed, was stopped or was cut off by the end of the daemon. The next daemon goes on with it. While the Cloud cannot be told, the item keeps the renewal token, its end and whose it was, and nothing else, once the keychain has taken it. The Cloud ends the session by itself, 24 hours after its last proof at the latest. After that it is not asked any more, and the item goes when the daemon next cleans up. A Cloud that does not answer has 15 seconds for each sign-in that is ended, and what is done here has time of its own.

An item that a sign-out has reduced only ever ends its session. When an old note is put back and names it as the one that counts, nobody is signed in.

**A note that may not last.** The new note can be there while the disk does not promise that it stays after a power cut. The daemon then tries again. While that fails, nothing is confirmed before the items of the ended sign-ins are reduced or deleted, because then none of them counts, whichever note comes back. The person may have to sign in again. When the keychain does not take that either, the answer is an error that says that the old sign-in can come back.

**One Cloud and one person at a time.** Only the same person at the same Cloud can sign in over a sign-in, or before a sign-out is finished. Everybody else is refused until after `herdsman cloud logout`.

**Google alone.** The Cloud names its client and its domain. A Cloud that names another provider gets nobody, because it could send people to a page of its own. The daemon takes the two spellings of Google that the server takes, here and not for usage reports.

**Another day in time.** 12 hours before the end the daemon gets a new proof with Google's grant and gives it to the Cloud. After a trouble it waits, for a minute at first and 15 at most. When Google refuses for good, the session goes on to its end, and the person signs in again. So does the person of a computer that slept through it. All ends are by the clock on the wall, because the other one can stand still in a sleep.

**No words of a Cloud.** What a Cloud answers to a failed call goes into no log and no answer. The daemon has a sentence of its own for each code.

**A sign-out does not tell Google.** Google would end every sign-in of that person with the same client, those for usage reports and those on other computers too. The grant is deleted from the keychain instead.

**The service is a beta beside the stable ones.** `herdsman.daemon.v1beta1.CloudLinkService` is in `proto/beta.binpb`. It returns no token. A browser cannot call it, and agents get no tool for it.

## What lost

- **Taking the place of somebody else after a question.** It needs a sign-out and a sign-in in one step, and each of the two can fail alone. `herdsman cloud logout` does it in the open.
- **One item for a Cloud, written over by the next sign-in.** A write that fails can have lost the sign-in that still worked.
- **The daemon's database for the note.** It would need a new schema, and an older herdsman refuses a database with one. A beta would take the way back from everybody.
- **A look at the keychain at every start.** It can show the person a question, also to those who never heard of a Cloud.
- **`identity.Account` for this too.** It keeps a grant and an ID token of its own. Here the session is what counts, and the two would have to change in one step.

## Consequences

A sign-in needs the daemon to run and a keychain that works.

Some things cannot be repaired. Two of them need a daemon that ends, a connection that breaks or a keychain that hangs at one moment, between the Cloud's work and the write to the keychain. When that was a new session, it stays open at the Cloud for up to 24 hours, and nobody has its tokens. When the tokens of a session were changed, the person has to sign in again.

A clock of this computer that runs ahead makes a session look ended here that the Cloud still has. The item is then deleted, and somebody else can sign in. Nobody has the tokens any more, and the Cloud ends the session after 24 hours at most.

When somebody deletes the note, its random names are lost with it. Nobody is signed in then. Items can stay in the keychain that no herdsman uses any more, and the Cloud ends their sessions by itself.

When somebody signs out at a Cloud that does not come back, a sign-in at another Cloud has to wait until the session has ended by itself, for up to 24 hours.

`herdsman auth logout` tells Google, so it also ends the daemon's way to new proofs for a Cloud when both use one client. The session then goes on to its end.

Every program that runs as the person can ask the daemon who is signed in, and can sign them in and out, as with `herdsman auth`.
