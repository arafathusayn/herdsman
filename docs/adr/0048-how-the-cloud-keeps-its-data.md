# 0048: How the Cloud keeps its data

Status: accepted

## Context

Herdsman Cloud decides who may see what. A restriction has to hold when the disk is full, when the process is stopped, and it must be possible to do it again on an older copy of the data. The store has to take tables of domains that do not exist yet, without knowing them.

## Decision

**One file, one process.** The data is one SQLite file in `db/cloud.db` of a data folder. The process that writes holds a lock on the folder from before the file is opened, so also through a migration, until its last transaction has ended. A folder is used only when it carries the id of the same installation as the file, which is compared before a migration and before any clean-up. Only init builds a database: a file without a version is refused as it is. The Cloud never makes a new file in place of a lost one.

**Domains own their ports.** `internal/cloud/sqlite` implements them. A domain brings a numbered schema file, an entry for each table, and its queries.

**Links end and are never deleted.** The schema refuses to delete a link, to change one that has ended, and to have two live ones of one kind and pair. A pair that is linked again gets a new generation.

**Purging is a list.** Each table names each of its columns: whose row it is, what is emptied, what a task tool calls it, and what stays. The store does not open when the list and the schema differ. What a purge has marked is refused by triggers that are made from the list. Deleted text is overwritten in the file, and the write-ahead log is emptied behind it. When somebody still reads what was there before, that happens at the end of the reading.

**Waiting has an end.** One caller at a time writes, one reads, and one reads lists of usage. Whoever waits for one of these leaves when their own time is over, or after 30 seconds, with an error that says that it can work later. So a call to the store inside another one, which would wait for itself, cannot stop the server. Such calls are a mistake all the same, but for a write inside a read, and tests refuse them.

**Room for restrictions.** The file has a limit, 20 GB unless set otherwise. When the limit is set below what is there already, removals still get room, once: the ceiling is stored, and no start raises it. The last part of it, 64 MB, is for restrictions, removals and purges. As much is kept in a file of random bytes, which is deleted when the disk is full. New content is refused until that file is back. The answer to a repeated request changes nothing and is never refused for room.

**Receipts.** Each change of rights, removal and purge is one transaction with its audit entry, its operation id and a numbered receipt. A receipt holds ids only, and a MAC over itself and the one before it. An ordinary write has no way to change links or to purge. The first receipt is made at init, so another key for the MAC is refused from then on. An action works from nothing but the content of its receipt, so that the receipt is enough to do it again. So the receipt of a new member has their issuer and subject too: they can be newer than the copy, and then come back without an email, as the person that their next sign-in finds.

A receipt also has the request that asked for the change: who sent it, from which computer, its id, and a digest of the whole request. The digest needs a key, which comes from the key for the receipts and the id of the installation. The store makes it for its own table and for the receipt, and no domain can write another one. A copy that does the change again keeps that too. So a request whose answer was lost, and that comes again after a restore, changes nothing. Each receipt has the version of its form, under the MAC. A program refuses a version that is newer than itself, and checks every older one.

**The id of a repository comes from its address.** It is made with a key of its own, which comes from the key for the receipts and the id of the installation, like the ids of people. The address has the one spelling of the contract, and any other is refused. A repository that is here keeps its id, and one that was removed and comes back is the same. An address never changes: another address is another repository. A project has nothing that names it for good, so its id is random, and its receipt has it.

**What the receipts give back.** No receipt has a name or an address. So a project that is newer than the copy comes back with its id, its people, its Project Admins and the links to its repositories, and its id stands where its name was. A Platform Admin finds it in the list and names it again. A repository that is newer comes back with its id and its links, and without its address. Until it has one, nobody gets it in the list of their own repositories. Whoever may add repositories to the project adds the address again. That gives the same repository its address, for all its projects, and makes no other link.

**No archive yet.** The receipts stay in the same file. They are numbered without a gap from the first one on, so that an archive outside can be added later and begin at number 1. A restore changes the epoch, and what was issued before does not count any more.

**Dates never go back.** The installation keeps the latest date that it has written, and each transaction that changes something moves it on. The transaction has one date for all that it writes. That is the time of the clock, or one millisecond after the latest stored date when the clock is not after it. A domain cannot bring another one. So dates tell the order of changes, one link ends before the next one begins, and no change is refused because of a clock. What was used follows other rules, because an acceptance, a report and a run of the clock are no changes of rights: see [ADR 0050](0050-what-counts-as-usage-in-the-cloud.md). A clock that was far ahead leaves dates that are ahead until the time has caught up. Times that come from elsewhere, and whether something has expired, are the matter of their domains.

**Definitions.** Any installation can write out its projects and repositories, the links between them, and what the list of tables calls their definition, as JSON. No people and no secrets are in it. Nothing here reads it: it is for a person who sets up a new installation by hand.

**An interrupted init** leaves a note in the folder. The next one removes the files that init makes, by their exact names. When there is any other name, it removes nothing.

## Consequences

A receipt cannot be changed. So this stays in the receipts after a purge: the id of the person, their issuer and subject where the change needs them, the label that their computer made at random, the ids of their requests and the digests of these, and when each change was. No email, no name and no title is there. A request can have had such a text, but without the key nobody can see from its digest whether they guessed it. The table of requests keeps the same as the receipts.

Two processes cannot share the work, and a second one waits or gives up.

**Nothing makes a backup by itself.** When the disk with the data is lost, only a file of `herdsman cloud backup` that lies elsewhere brings it back: see [ADR 0064](0064-how-a-cloud-is-backed-up.md). The status says so.

A purge writes each page that it empties. When the disk is full, a purge that needs more than the reserve is refused, and a removal still works.

Operation ids and receipts are kept without an end. They are small, and the limit of the file holds for them too.
