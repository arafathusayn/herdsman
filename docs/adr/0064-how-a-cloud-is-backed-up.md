# 0064: How a Cloud is backed up and comes back

Status: accepted

## Context

The Cloud keeps everything in one file ([ADR 0048](0048-how-the-cloud-keeps-its-data.md)). A copy of the folder can be made only while the server is stopped, and it has the sign-ins in it. When an old copy is put back, whoever was removed since then has their rights again, and their old sign-in works too.

A tool that follows the live file is no way out. Such a tool makes tables of its own, and the store refuses a file with a table that nobody has listed.

## Decision

**A command makes one copy.** `herdsman cloud backup` writes a new file. When and how often, and where the file goes, is for the operator. It runs beside the server as a process of its own, and only reads: SQLite gives it the state of one moment, and nobody waits for it. It does not take the lock of the store, and needs no receipt key. It gives up after ten minutes, because the server cannot empty its write-ahead log of purged text while somebody reads.

**No secret is in a backup.** The list of tables says which ones have sign-ins or keys, and these are emptied in the copy. A table without an entry stops the backup. A test names every table by hand, so whoever adds one decides whether its rows may leave. To delete is not enough: SQLite leaves pieces of deleted rows in pages that it goes on using, also with `secure_delete`. So the database is written anew into a second file (`VACUUM INTO`), and only that one is used. A restore does the same once more. A plain `VACUUM` would hold the whole database in memory, because herdsman keeps SQLite's temporary data there.

**A backup reads every receipt.** It checks that each one can be read and names the one before it. It has no receipt key, so it cannot see whether somebody changed one. Only a restore does, so the guide says to keep the last good backup until a newer one was restored once.

**Nothing is called a backup that no restore would take.** The program has to know each kind of change in the copy, as at a start. And there has to be an admin for whom a restore could close it. So there is no backup before the first admin has signed in once.

**The copy is made elsewhere.** Until the secrets are out, it lies in a private folder for temporary files, never beside the new file, which can be on the disk of somebody else. That folder goes at the end, also after an error. A mark in it says that it is ours. The mark gets its name only after it is locked, so the next backup can tell whether the maker still lives. If not, it removes the files that a backup makes, and the mark last. It leaves everything else.

**The new file gets its name at the end.** It is written beside that name, and linked to it when it is whole. A name that is taken is an error, and what has the name is never removed.

**The server keeps its room.** Before the copy, the disk of the temporary folder has to have room for it twice and for 128 MiB more. Before the new file, its disk has to have room for that and for 128 MiB more. Two backups at once would each count the same room. So a backup locks the folder of the installation, and a second one is refused. To wait instead would let the calls of a job pile up. Two installations that share a disk do not know of each other, and the guide says so.

**A backup is always encrypted,** with a key of its own. The file begins with a random salt. From salt and key comes a key for this file alone. Then follow chunks of 64 KiB under AES-256-GCM. The nonce of a chunk is its number and whether it is the last, so a chunk that is changed, moved, left out or cut off is noticed. All parts are of Go's standard library, and joining them this way is a known construction for streams. The key is symmetric: whoever takes the server can read the backups that they find. A public key would prevent that, and needs a larger format of our own or another dependency.

**A restore makes a new folder,** and refuses a name that is there. It works in a private folder beside it, which gets the name in one step that never replaces anything. A disk that has no such step is refused. After an error, only that private folder goes. The restore checks the database, that every receipt is there, and that all of them are one chain under the receipt key. It begins a new epoch, so no sign-in, token or proof from before counts. It ends the run of the old clock, so no work is dated behind the copy. The new name of the epoch also ends the marks between the pages of lists.

**A date that has not come yet needs a person.** When the clock of a Cloud was once far ahead, its last date is in the future, and the copy has it too. A restore cannot tell this from a clock that is behind now. With a clock that is behind, a token for usage from before the restore could count after it. So the restore refuses, unless `--time` gives the time that another clock shows. It may be 5 minutes behind the clock of the computer, because typing takes time, and 1 minute ahead of it. The restore compares them before all other work, also for a copy that does not need it, and goes on from there by the elapsed time. If somebody sets the clock meanwhile by more than a minute, it refuses. A plain yes was the other way. It would stay in a script, and says nothing about the clock.

Then the two dates of the installation are different. The epoch begins at the written time or at the time of the clock, whichever is later, so people can sign in. The last date goes on after the one in the copy. If it went back, a membership that began under the wrong clock could not be ended, because an end is never before its start. The wrong dates stay: they are in the receipts, and decide who sees what. An end of access that was dated ahead keeps somebody out until an admin removes them and takes them back. If that is the only admin, nobody can do it before that date.

The backup can also have been made while the clock was ahead. Then the time in its first line is wrong too, and changes from after the backup can have earlier dates. So a restore with `--time` never names a date from which to repeat them. It asks for a record from another clock of when the backup job started. The time when the file arrived elsewhere is too late for that. This does not depend on whether the last date has come: waiting makes no date right. A restore without `--time` names the date, and says when it is wrong.

`herdsman cloud backup` warns when the copy has such a date. The backup is good, so the exit code is 0.

**It does not claim to know what is missing.** The receipts of the copy end where the copy ends. Without a receipt archive outside the server, nothing shows whether a removal came after that. So the command prints the time of the backup and of its last change, says that whoever was removed later is back, and names the commands that repeat it. It starts nothing.

**A restored installation is closed.** `--admin` names one person, who has to be a Platform Admin in the backup and not removed. The operator chooses, because the list of admins in an old backup can have a former one in it. Until somebody opens the installation, only this person can sign in, in whatever way. This is asked where a sign-in is made and again at each use of one. Everybody else gets the refusal that says nothing. Usage gets a 503 and not a refusal, so the computers keep it.

This is a field in the settings, and not a table. It then needs no new form of the database, a backup has it without further work, and an older program refuses the settings instead of serving an open Cloud.

**`herdsman cloud open` opens it, on the stopped server.** It needs the folder and the receipt key, which only the operator has, and the lock of the store. A call to the running server was the other way. It would need a new call in the contract, a right for it, a receipt, and a server that changes this while requests run. And the one who opens would be the admin whom somebody chose from an old list. The person who has the keys of the server decided on the restore, and also decides on its end. The log of changes does not have the opening in it. A server reads the settings only when it has the lock of the store, so it never starts with the state from before an opening.

## Consequences

The Cloud still depends on what people know. An operator who opens it before a removal is repeated lets that person in again. The person has to pass Google's sign-in, so a closed account at Google keeps them out. A receipt archive outside the server could say when nothing is missing. It is not built.

While it is closed, nobody can work with the Cloud. A computer drops its oldest reports when more than 10,000 wait.

A backup keeps people who are purged later. Nothing deletes old backups.

After a restore with `--time`, no work in projects is taken until the last date has come, as before it ([ADR 0050](0050-what-counts-as-usage-in-the-cloud.md)). A written time cannot repair that: a membership that ended under the wrong clock would take new work. The log of the server says so at its start and when it begins, with the date, and also when the clock has caught up.

The restored installation has the same receipt key and the same ids. When the old server still runs, there are two, and nothing notices.

A program that is killed can leave a hidden file `.herdsman-cloud-*.part`, or a hidden folder `.herdsman-cloud-restore-*` with the data in plain text. Nothing removes these, because nothing can tell whose they are. A restore names such folders when it finds them beside the new one.
