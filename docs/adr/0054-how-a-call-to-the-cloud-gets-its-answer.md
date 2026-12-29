# 0054: How a call to the Cloud gets its answer

Status: accepted

## Context

The guard of the server says who asks ([ADR 0053](0053-how-a-server-of-the-cloud-starts.md)), and the table of rights says what that person may do ([ADR 0046](0046-the-cloud-s-rights-are-one-table.md)). Something has to join the two with the data, so that no answer is based on rights from a moment ago, and so that the audit misses nothing.

## Decision

**A use case decides and reads in one transaction.** It checks the sign-in there again, starts a guard of the rights, and gets its data sealed. `internal/cloud/decision` does this for every use case, and `internal/cloud/directory` is the one for people. A test refuses a second place that starts a guard of the rights, and a surface that asks the rights itself.

**An answer leaves after its audit entry is stored.** The entries are written in a second transaction, because a refusal undoes the first one. That second one checks the sign-in once more. When the entries cannot be stored, or the access has ended in the meantime, there is no answer. The end of the access goes before every other error, because somebody who is out must not hear what became of an order. A caller who does not wait is recorded too.

**The guard holds each answer until its sign-in was checked once more.** A handler writes into memory and has no way to the connection. The guard follows the sign-in from the first check until the last byte is out: it asks again directly before it sends, and when the access ends while a slow reader takes the answer, it cuts the connection. This is in the guard and not in the routes, so no route can forget it. Only the answer that a change was made goes out in any case, also when it ended the access of the caller. The table of rights says which actions change something.

**A change is decided in the transaction that writes it.** So nothing can come between the decision and the change. Its audit entry names the rule and is in the same transaction, together with its receipt.

**A right that is taken away counts at once, also for an answer under way.** Every link ends in one of two functions of the store. They note who can read less without it, and after the commit the store tells it, so no change can forget to. Then the open answers of these people are dropped, and the caller gets `unavailable`, after which a client asks again and is answered by the rights of now. The sign-in goes on.

Not only the person whose link it was can lose a right. Somebody who leaves a project takes their address out of the sight of the others there. The kind of the link says whose answers are dropped. It can be more people than lose a right, because to ask again costs little, but never fewer. A test ends every link in thousands of small worlds and looks at who can read less.

| Link that ends | Whose answers are dropped | Why |
| --- | --- | --- |
| `belongs_to` | that person | No right looks at it. |
| `platform_admin_of` | that person | Others may read about somebody whatever role they have at the platform. |
| `holds` | that person | Tasks are given to their own key. Who may read about a connection does not depend on the link. |
| `admin_of` | everybody in the project | The person loses the project, and the others there lose the person. |
| `member_of` | everybody in the project | The same. |
| `includes` | everybody | Each member of the project loses the repository. |
| `tracks` | everybody | Each member of the project loses the list and its tasks. |
| `in_list` | everybody | The task leaves the project of its list. |
| `part_of` | everybody | No right looks at it. |
| `about` | everybody | No right looks at it. |
| `assigned_to` | everybody | No right looks at it. |

A kind that is new is for everybody until somebody has looked at it, and a test wants its row here.

A state is no link. The end of somebody's access and their removal end their own sign-ins, and the removal ends their links too. When a person is purged, nobody loses a right, but the answers of everybody are dropped, because they could still have what is to be gone. A new address of a person takes no right away, and an answer under way has the one of before. Usage stays with the project that it was recorded for, so no link takes it from anybody but the one who read it as an admin of that project. Who is the last Platform Admin plays a part only in changes, which are decided when they are written.

**What a call has made for a caller who does not hear of it is taken back.** A sign-in, a renewal and another day tell the guard how, as soon as the tokens are made. When the guard drops the answer, for any reason, the session is ended. After a renewal the old token is used up, so nobody could go on with that session either. Once the guard has let the answer out, it can only be lost on its way, and then the session lives until its end.

**An entry uses the reserve of the disk only for an allowed order that takes something away.** So an admin can repeat a removal on a full disk, and a caller who is refused cannot use up the room that this needs.

**The audit has one entry for each action and rule of a request.** For a list, the object is `list` and not each row, also when it finds only one. A refusal begins with `refused:`, an order that was allowed and did nothing with `not-done:`, and one that came again with `done-before:`. A list of usage that did not get its turn ([ADR 0050](0050-what-counts-as-usage-in-the-cloud.md)) was not decided and has no entry.

**A usage report is decided like a change, and only a refusal is in the audit.** The computer sends it with a token of the identity provider and has no session. The transaction that keeps it checks the person and their rights again, so the end of an access stops also a request that began before. It asks once more after the writing, because the token can run out in it; then nothing is kept and the answer is a 401. An allowed one gets no entry: a computer sends every few minutes, and what is kept names its person already. Records of work in projects come with a session, and each request has one entry.

**Ids from a caller are checked for their form first.** They go into the audit, which holds no text. What has the wrong form is `invalid`, with the name of the field and without the text, and is not in the audit.

**That somebody is the last Platform Admin is a part of their rights.** Only a caller who may read those gets `last_platform_admin`. Everybody else gets `denied`.

**An order for a role has its receipt also when it changes nothing.** Somebody can get the role of a Platform Admin only while they are here, and the last one keeps it: the rights say so, and the transaction that takes the role away looks again. A grant that comes a second time, after the role was taken away, does nothing.

**A sign-in tells who signed in with the same question as `WhoAmI`.** When that has no answer, the new session is ended, because nobody would know of it. The proof is used up then, so the failure is `not_signed_in` and never one after which a client sends the same request again.

**Refusals have the form of the contract,** also those of the guard. An error that is not expected is `unavailable` with a time to wait. The log gets the types of the error and not its text, which could hold parts of a request.

**The program has no setting for the time or for the keys of Google.** Whoever could set them could sign in as anybody. The test from the outside builds the program with another version of one file.

## What lost

- **The entry of a reading in the transaction that reads.** Each question would hold the one writer while it reads, and a refusal would take its own entry away.
- **An entry for each row of a list.** A list of 500 people would write 500 entries, and say no more than who saw the list.
- **The last check in each use case.** The answer is written later, and a new use case could forget it.
- **An answer without an entry when the disk is full.** Then the time of trouble is the time in which nobody sees who read what.

## Consequences

Each reading writes to the disk once. An answer is in memory as a whole before it goes out, and has at most 4 MiB.

On a full disk nobody can read about people. Ending an access, removing and purging still work.

There is no limit yet on how often somebody may ask.

A sign-in, a renewal, another day and a sign-out have no audit entry of their own. The first admin has one.
