# 0051: The contract of the Cloud

Status: accepted

## Context

The daemon, the command line, web pages and other people's programs will all call a Cloud, over networks that lose answers. The stable contracts may never lose a field, and nobody has used this one yet.

## Decision

**It is a beta with a baseline of its own.** The package is `herdsman.cloud.v1beta1`, unary, on the binding that every herdsman service uses. `proto/beta.binpb` holds it apart from the stable baseline. A breaking change fails the check until somebody writes that file anew, so it can happen, and not by accident.

**The rules are for all calls.** They stand in the contract's README, and tests read the descriptors for their shape: an `operation_id` on every change, pages with a limit, times in milliseconds, and secrets only where somebody signs in. "Does not exist" and "not yours" are one failure with one text. One call that writes has no `operation_id`: `SendProjectRecords`, because its records count once by their series, and an id for each batch would fill the database.

**Each call names its right.** `internal/cloud/surface/rpc` has the table from call to action. Guard tests hold it against the contract, against the table of rights, and against a second list of what each call has to ask for. A call without an entry fails them. A change is one action, so there is no "set role" and no call that changes a role on the way.

**The Go client carries the difficult part.** `sdk/cloud` renews the access token a minute before it ends, once for all calls that wait, also when it fails, and finishes a renewal although its caller gave up. It sends the same bytes again after a trouble that can pass, so the id stays. A request with a token that works once is repeated only when nobody was reached, or after one of four codes that say that nothing was done. Where the session is kept is a port with two methods.

**A session has one address, one person and one owner.**

- It is kept with the address of its Cloud and is used for no other. After a move the person signs in again. A Cloud that names another address than the one that was asked gets no sign-in, and nobody follows a redirect.
- A call belongs to whoever is signed in when its method is called, before anything is encoded. When somebody signs in or out meanwhile, it fails. It goes out as nobody else, and no new try of it begins. A try that still waits for a connection, or on HTTP/2 for its turn on one, is stopped at that moment, and so is a repeat that the transport makes by itself. Waiting attempts are cancelled. A read already being handed to the network may reach the Cloud even if the caller sees cancellation. An attempt already sent may still return its answer. On HTTP/1 that moment begins when a request without a body has its connection. Such a call only reads, and with the caller's own token.
- A sign-out belongs to that person too. When somebody else has signed in while it waited, it fails and leaves them alone.
- A sign-in as somebody else signs the one before out. The Cloud is asked once, with the usual repeats, to end the earlier session after the new one is kept. The new person does not wait for more than that and gets no error for it, because nobody has the earlier tokens any more.
- A session that cannot be read is not taken for nobody. A sign-in then fails before it asks for a new one, or the session before would live on with nobody to end it.
- A sign-in counts when its session is kept. When that fails, whoever was signed in before still is, and the Cloud is asked to end the new session. Only tokens of a renewal stay in memory until they can be kept, because the ones before them are used up.
- The daemon is the only owner of the session of an address on a computer. Every other program asks the daemon. Two owners would use up each other's renewal token, and one could bring back what the other has signed out.
- An answer without whole tokens and times that can be right replaces nothing. Whether a session has ended is for the Cloud to say, because the clock of the computer can be set.
- After a sign-out the client begins nothing for that person any more but the sign-out itself, within the limits above. Deleting the session and telling the Cloud are tried both, and what fails is tried again with later calls, for as long as the program runs. The next sign-in finishes it first, or fails.

**The sum of a project goes by the role.** Members get none, because two sums that differ by one person show that person. A Project Admin gets whole series of everybody that began after the start of their present term, and a Platform Admin gets all. The rows of the caller's own work are the same for everybody. The start of a term is in milliseconds from the database to the answer: rounded to seconds, work from just before it would be in the sum.

**Secrets and email addresses are marked in the contract** with `debug_redact`. In Go, `fmt`, `slog` and `encoding/json` leave them out of a pointer to a message, also inside other values. That is a net and no permission: only `Redacted(message)` and single ids are for a log. A guard refuses a logger in every file of the Cloud's packages that has the messages of the contract.

## What lost

- **An operation id at the sign-in.** To answer a repeat, the Cloud would have to store tokens in plain text.
- **Different answers for "not there" and "not yours".** They help an honest person a little, and somebody who guesses ids a lot.
- **Two processes with a lock around the keychain.** The lock would have to hold over the network call and on every system.
- **A list of hosts that ignore case in the path of a repository.** Both sides would need the same list for ever. All addresses are in lower case instead, so two repositories that differ only in case count as one.
- **`google.protobuf.Timestamp`.** The other contracts have numbers, and the clock of a project record needs a rule for rounding.
- **The stable baseline from the start.** Every early mistake would stay for good.

## Consequences

A client that loses the answer to a renewal has to sign in again.

The generated `String` method and the encoders of protobuf still print secrets. So does everything for a message that is copied and is no pointer, and `fmt` for a session or message in a field that is not exported. The guard sees imports only: it does not notice a message that is handed to a logger in another file.

When `SignOut` gives an error and the program ends before a later call could finish it, one side or both can still have the session. What is left in the keychain is good for a new program until the Cloud was told. What the Cloud did not hear ends 24 hours after the last proof at the latest. That is also so for the session before a sign-in as somebody else.

`herdsman spec` prints the stable contracts and not this one.
