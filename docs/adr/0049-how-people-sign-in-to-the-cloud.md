# 0049: How people sign in to the Cloud

Status: accepted

## Context

A Cloud belongs to one organisation, and its people have Google Workspace accounts. Usage reports already carry a Google ID token. Such a token names the client that asked for it, not the server that it is meant for. A server that gets one can pass it on to another server of the same client. Google also does not say when an account ends, and an ID token cannot be called back.

## Decision

**A person is an issuer and a subject.** Google's two spellings of its issuer become one before anything else looks at them. The email is only shown.

**The id of a person is made from the issuer and the subject**, with a key that belongs to the installation. So a copy that does not know somebody yet, such as a restored backup, gives them the same id when they come, and what the receipts say about that id is about them. The key comes from the key for the receipts and the id of the installation. Whoever restores needs both anyway, and nothing more has to be kept or can be lost. Another installation gives the same person another id. Without the key nobody can go from an id to the person, or check a guess. Somebody who is here already is found by the issuer and the subject, and keeps the id that they have. A purge and a return change nothing about the id. The way to it never changes. If another key for the receipts can be set some day, the first one has to stay for the ids.

**A sign-in is an exchange.** The Cloud gives a challenge for 5 minutes. The computer signs in at Google with a nonce made of the Cloud's address and that challenge, and sends the ID token once. The Cloud makes the nonce from the address in its own settings. A token that was fetched for another address does not fit. The challenge is used up in the transaction that makes the session. It carries its own time and a code of the running process, so only used ones are stored.

**The Cloud's own tokens are random texts.** The store has their SHA-256. An access token lives 5 minutes. A renewal token works once, and a second use ends all tokens of that sign-in, in the transaction that sees it. When there is no room for that write, a second one ends them from the space that is kept free.

**Everything ends at the mark**, 24 hours after Google last vouched for the person. A new ID token of the same person and client moves it, together with a live renewal token. It has to be newer than the last one and at most 5 minutes old.

**A sign-in belongs to one computer.** The computer makes a random id for itself and sends it with the exchange. The id stays until the end of the sign-in, and no renewal can change it. The Cloud checks only its form, not that it is random. It is a label that counts for this person alone and proves nothing. The person's own repeats and usage need it, and nobody else sees it.

**A sign-out ends one sign-in.** Any of its tokens that the store still knows does it. The answer is the same when there was nothing to end.

**A refusal is one of two.** Either Google's token or the challenge was not taken, or the token of the Cloud does not count. In the first case a renewal token stays good. More than that stands only in the log.

**The ID token of a usage report only adds usage.** It makes no session and no admin.

**An admin can end somebody's access, remove them, or purge them.** Each request reads the stored state, so an end counts from the next request on. A request that began before asks once more in the transaction that writes its result. Open answers are cut. A removed person stays, and their identity is refused. What others write for an end or for the first admin is in the same transaction: the receipt, the entry in the audit, the links that end, and the waiting work that stops.

**An end is an order.** It names who gives it, the rule that allows it, and an id of its own. The same order a second time does nothing. Whether it is allowed is asked once more inside the transaction. The function that ends the access the first time also does it again from the receipt, on a copy that may not know the person yet. To take somebody back is an order too, with a receipt, or a restore would remove them again. The receipt has the time of the end by the clock of the sign-ins beside the date of the change. The store can date a change later than it was, and an end with such a date would lock the person out.

**The store is opened with the changes of people.** They are the only ones that end or remove somebody, so no program can remove a person and leave their sign-ins alive. The store does not open when it holds the receipt of a change that the program does not have.

**The store has one place for each thing.** The email is in one column. Whether somebody was removed stands in the list of blocked identities, and the row of the person reads it there. An end and a sign-out may use the room that is kept free for restrictions. An ordinary write has no way to let somebody in, to end their access or to block them; only the port of people has. Everybody else gets the changes with no more than two calls: to make one with its receipt, and to ask whether an action is known.

**A transaction is over with its first error.** SQLite can roll back by itself after an error of the disk, and a statement behind that would stay. So each further statement in the store of the Cloud gets the first error and does not run. Below that, for every database of Herdsman, SQLite is asked before each statement and before the end whether the transaction is still open.

An end is compared with the time of the challenge at a sign-in, which is our own clock. A usage report has only Google's time, so its token counts when it is more than a minute younger than the end.

**A usage token counts for less than 61 minutes** after Google issued it, or for less than a minute after its own end if that is earlier. The minute is the tolerance between two clocks. A request that came in before may finish until that same moment, and not later.

**A stolen sign-in counts for nothing at once.** When a used renewal token comes again, two hold it. The server refuses the whole sign-in from that moment and cuts its open answers, also when the store cannot write. Then the server tries again to end it in the store: after one second, after pauses that double up to one minute, and once more when it stops. Before that last try it lets no renewal begin and waits for those that run. If the try fails too, or a renewal does not end within five seconds, `herdsman cloud serve` ends with an error that says so.

Only the running server knows a stolen sign-in whose end is not stored. If the server dies before a try worked, that sign-in counts again after the restart. Whoever has its newest tokens can use them until 24 hours after the last proof of the provider. They cannot make that longer without a new proof. It is over sooner when a used token comes once more, or when an admin ends the access of the person.

**A restore starts another epoch.** The store makes a random text for it, because the same copy can be restored twice. Sign-ins of another epoch do not count, and neither does what Google issued before the epoch began. The rules here only read the epoch.

**The time here is the time of day at the start of the process, and what has elapsed since.** Nobody can set what has elapsed, and it counts the time that the machine slept. The time of day must agree with it to within a minute in both directions, however many small differences it took. Until both agree, everything that lets somebody in answers "unavailable". An open answer has a timer of its own for the mark, and the store is asked again each minute. Timers stand still while the machine sleeps, so the time is also checked before each part of the answer goes out, without a question to the store.

**An end works with any clock.** If nobody knows the time, the end counts at once, but it gets no date, because a wrong one would stay. It gets its date from the first proof that comes when the time is known again. That proof is refused. After that a sign-in counts if its challenge is newer than this date, and a usage token if Google issued it more than a minute after it.

`internal/cloud/people` has these rules and names what it needs: the check of a token, the store, the rights and the waiting work. `peopletest.Contract` is what every store has to pass. `internal/cloud/adapter/googleid` checks Google's tokens. The check of the signature is in `internal/idtoken`, which the daemon's sign-in uses too. What a token has to say stays apart: the daemon takes any provider, one spelling, and `email_verified` only as a boolean.

## What lost

- **The ID token at each request.** It could not be called back, and any server that got it could use it.
- **An authorization server of the Cloud now.** Only other programs need it. It can take the place of the exchange later without a change to people, ends or the mark.
- **Tokens with a signature of the Cloud.** They would need no look at the store, but then an end would not count at once.
- **A new answer for a renewal whose answer was lost.** A thief could ask for it as well. The person signs in again.
- **A random id, and a receipt when somebody comes.** The receipt would have the subject at Google of everybody who ever sent a report, and a purge cannot take anything out of a receipt.

## Consequences

A computer that slept past the mark needs a sign-in in the browser. So does one with a sign-in that a restart of the Cloud interrupted.

Google's keys are fresh for as long as Google says, but at least 5 minutes and at most 24 hours. When the Cloud cannot get new ones, the known keys count for 6 more hours. The computer may still reach Google then. A fresh ID token that a known key signed is real proof, and it moves the mark. Without a fresh proof nothing moves, and access ends at the mark.

A key that nobody knows leads to a fetch at most once a minute after an answer of Google, and once in 10 seconds after a failure. A fetch takes 10 seconds at most. A token gets a refusal only if Google was asked about its key. Otherwise the answer is "unavailable", and the sender can try again.

Two processes on one store would not accept each other's challenges, and an end in one would cut the open answers of the other only after up to a minute. The Cloud runs as one process.

A usage report with a token from before a sign-out everywhere, or from the minute after it, is refused until the computer has a newer one. The same goes for the minute after an installation is made or restored. Herdsman 1.0.0-rc.1 loses nothing by it: it keeps the reports, asks for another token at once, and if that one is refused too, tries again about an hour later.

When somebody sets the clock by more than a minute, the Cloud answers "unavailable" until the clock is right again. If it was wrong when the process started and is corrected later, the process has to start anew. A machine that slept needs neither.

After a virtual machine was paused, or restored from a snapshot, what elapsed can lack that time. Whoever runs it sets its clock first and then restarts the Cloud.

If the clock is set back while the Cloud is off, a sign-in can last longer than 24 hours by as much. A sign-in that last got tokens more than a minute later than the new time does not count.

If the clock was wrong when the process started, nothing shows it. An end can then get a date that is far ahead, and that person cannot sign in. An admin corrects the clock, restarts the Cloud, removes the person and takes them back. Taking back dates the end anew. Nothing else ever makes an end earlier.

A token of Google from the future means that our clock is behind, so it gets "unavailable" and no refusal. With a clock that is ahead from the start, a good token looks as if it had expired.

The shown email is the one of Google's newest token, not of the last one that arrived.
