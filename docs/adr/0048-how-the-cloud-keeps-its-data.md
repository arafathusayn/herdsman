# 0048: How the Cloud keeps its data

Status: accepted

## Context

Herdsman Cloud decides who may see what. A restriction has to hold when the disk is full, when the process is stopped, and it must be possible to do it again on an older copy of the data. The store has to take tables of domains that do not exist yet, without knowing them.

## Decision

**One file, one process.** The data is one SQLite file in `db/cloud.db` of a data folder. The process holds a lock on the folder from before the file is opened, so also through a migration, until its last transaction has ended. A folder is used only when it carries the id of the same installation as the file, which is compared before a migration and before any clean-up. Only init builds a database: a file without a version is refused as it is. The Cloud never makes a new file in place of a lost one.

**Domains own their ports.** `internal/cloud/sqlite` implements them. A domain brings a numbered schema file, an entry for each table, and its queries.

**Links end and are never deleted.** The schema refuses to delete a link, to change one that has ended, and to have two live ones of one kind and pair. A pair that is linked again gets a new generation, which begins no earlier than the last one ended, whatever the clock says. The same holds at an end that takes one link at a time.

**Purging is a list.** Each table names each of its columns: whose row it is, what is emptied, what a task tool calls it, and what stays. The store does not open when the list and the schema differ. What a purge has marked is refused by triggers that are made from the list. Deleted text is overwritten in the file, and the write-ahead log is emptied behind it. When somebody still reads what was there before, that happens at the end of the reading.

**Room for restrictions.** The file has a limit, 20 GB unless set otherwise. When the limit is set below what is there already, removals still get room, once: the ceiling is stored, and no start raises it. The last part of it, 64 MB, is for restrictions, removals and purges. As much is kept in a file of random bytes, which is deleted when the disk is full. New content is refused until that file is back. The answer to a repeated request changes nothing and is never refused for room.

**Receipts.** Each change of rights, removal and purge is one transaction with its audit entry, its operation id and a numbered receipt. A receipt holds ids only, and a MAC over itself and the one before it. It is in force at once, and safe only when the archive has stored it. An ordinary write has no way to change links or to purge. The first receipt is made at init, so another key for the MAC is refused from then on. An action works from nothing but the content of its receipt, so that the receipt is enough to do it again.

**The archive is a port.** Its first adapter is a file. An old copy of a chain looks whole, so its end is also written to a witness. Data, receipts and witness each need a volume of their own, or the adapter does not start. The witness holds the last receipt and the number that the file system gives the file. It is told the new end before an append and again when the file is on the disk. So the archive gives no answer when it ends before or behind its witness, when it was put back as another file, and when the witness is missing. One lock covers all of an append, for every process.

**One volume.** Whoever has no other volumes says so at init. The installation is then stored as one with definitions only: it has no archive, nothing is ever reported as safe outside, and its status says so. Init has no default for this. An archive can be added later. All receipts from the first one on go there before the installation counts on it.

**One archive.** An installation keeps its archive for its whole life. It refuses to move to another one, because the old one would still look whole, and lack what was taken away since.

**Definitions.** Any installation can write out its projects and repositories, the links between them, and what the list of tables calls their definition, as JSON. No people and no secrets are in it. Nothing here reads it: it is for a person who sets up a new installation by hand.

**An interrupted init** leaves a note in the folder. The next one removes the files that init makes, by their exact names. When there is any other name, it removes nothing.

## Consequences

Two processes cannot share the work, and a second one waits or gives up.

There is no backup and no restore. When the disk with the data is lost, the installation is set up again by hand.

The file adapter proves that receipts and witness belong together, and no more. When both volumes are set back to one earlier moment, as by two snapshots, or both files are overwritten in place with copies from one moment, it notices nothing. So the two must never be backed up or put back together. An archive on another computer that only appends would notice it.

Both files need a file system that keeps the numbers of its files, which FAT and exFAT do not. A copy of the archive on a new disk is not accepted.

A purge writes each page that it empties. When the disk is full, a purge that needs more than the reserve is refused, and a removal still works.

Whoever loses the archive cannot add another one. The installation goes on, and its later changes stay in force without being safe.

Operation ids and receipts are kept without an end. They are small, and the limit of the file holds for them too.
