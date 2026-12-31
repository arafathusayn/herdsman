# 0069: Usage sessions go on after a clean stop

Status: accepted

## Context

An agent runs longer than the daemon: an upgrade restarts the daemon, and the agents work on. What the daemon knew of their usage was only in its memory. After a restart their messages were refused, and what they used from then on was missing without a word.

A count must never be too high, and a person who signed out or switched something off must not find old numbers sent after that. So a state that is written and read again is dangerous when it is not the last one.

## Decision

**The memory counts, and one file is written at a clean stop.** `run/usage-<run>.db` in the private folder has the sessions, what was counted of them, and the reports that nobody took yet. Nothing is written for a message. The file has the issuer and the subject of the sign-in, as the account database has them, and otherwise digests of ids and secrets. It has no secret and no text of a message.

**It counts once, and only for the next daemon.** Each start writes the name of its run into `daemon.json`, before it opens the port and at no other time. So nothing that hangs after the end of a daemon can change the name of the next one. Until a run counts something, an empty file with its name says that nothing is left of it. The first count deletes that file, and a run that is killed before that leaves no note of a loss. The file has that name too. A start reads only the file of that run and removes those of all others. It uses it only if it could delete the file or write another name before it used anything. When it is not sure of either, that daemon reports nothing and says so. It also reports nothing when it cannot write its name and no run had one before, because nobody would notice a loss then. The start first tries to move the file out of its place, so that a file that ends its reader does not end every start. A start that is killed after that move loses the sessions, with a note. When the file cannot be moved, it is read where it is, and that protection is missing.

**Nothing changes the usage once a stop has begun.** A gate lets in no new work and waits for what is inside. The port, the sessions in the herdr app and the senders close in the same time. All of it has 5 seconds. A file that is not complete by then does not get its name any more. One that was complete in time may still be on its way to its name after the 5 seconds, and the stop does not wait for that. The next start uses it when it is there, and otherwise says that the sessions are lost. When it comes later than that, it is in the place of no other file, because each run has a name of its own, and no start reads it.

**A session goes on only for the same sign-in and the same process.** Its organisation has to have the sign-in that the file names, and the keychain has to agree. The record of the agent has to name a process that still runs, and the port has to be the same. Until the sign-ins of all its organisations are checked, its messages get 503, and the tools send them again. After 30 seconds, or when a check fails, the others go on without the one that is late. A session whose process ended is over for all of them at once, before any of them takes it up. Each notes at its own check that something is missing. That it is over is in the file too, so it stays over when an organisation still waits at the next stop and the tool could be counted again after that.

**What is lost is said.** After a crash, a kill, a stop that took too long, or a file that cannot be used, the sessions are not counted any more. `herdsman usage status` then says since when counts may be missing. That is the last contact with the daemon that did not end properly. A `daemon.json` that is there and cannot be read is a loss too, and the write that replaces it has the note. The note stays.

## What lost

- **A write for each message.** A crash would lose less. But each message would wait for the disk, and a state on the disk that is older than what was sent counts twice.
- **The state in the account database.** One transaction could cover both. But it grows the database that every other part needs, and an older herdsman would not know the rows.
- **Asking the tools again after a crash.** They send sums since their own start or differences, and nobody knows which part of them was reported.

## Consequences

A restart or an upgrade loses no usage when the daemon can end in time. The first upgrade to this version still does, because the version before it leaves no file. It leaves no name either, so the status cannot say so.

An address can get one batch of reports twice when the daemon dies between the answer and its note of it. The ids are the same, so the receiving side counts it once ([ADR 0042](0042-how-usage-reports-are-sent.md)).
