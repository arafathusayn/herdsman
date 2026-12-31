# 0050: What counts as usage in the Cloud

Status: accepted

## Context

Herdsman 1.0.0-rc.1 is released and sends usage reports as OTLP logs. Only the address in its settings can change. A recording of that program shows that it drops reports for good after some answers and keeps them after others. The same report can come many times, with larger numbers, late, and in any order.

Its reports name a person and no project. Work in a project needs records of its own, and both the people and the repositories of a project change.

## Decision

`internal/cloud/usage` has the rules, `internal/cloud/adapter/otlplogs` reads the requests of rc.1, and `internal/cloud/intake` is the address, `POST /v1/logs`. The person is that of the credential, whatever a report says.

**What the Cloud answers.** Whatever can pass is a 503 with a time to wait.

| Cause | Answer | What rc.1 does then |
| --- | --- | --- |
| Reports are kept, or were kept before | 200, `{"partialSuccess":{}}` | marks them as sent |
| Some can never be right | 200 with their number, after the good ones are kept | sends halves until it knows which; drops only those |
| Store or room of the person full, store locked, sign-ins cannot be read, too many reports at once, panic, stop, body that breaks off | 503, `Retry-After: 30` | keeps all, tries again after 30 seconds or more |
| Cloud not there: connection cut, 502 or 504 of a proxy | none of ours | keeps all, tries again |
| No valid token | 401 | keeps all, renews the token once, then tries once an hour |
| Person removed, or without the right to send | 403 | keeps all, tries once an hour |
| Body that is no logs request | 400 | sends halves, then drops; it cannot write such a body |
| Over 8 MiB or 1,000 records | 413 | sends halves until they fit |
| Anything else | never sent | 500 would drop all reports of the request |

rc.1 puts at most 100 reports into a request. All parts have a known length, except the names of a limit and of a plan, which it takes from the AI tool. While the two names have up to 13,000 bytes together, every request fits. A larger one is split. No length of a name is refused by itself, so only a single report over 8 MiB would be lost.

The name of a limit is kept word for word, with every kind of space. One case is lost for good that the local report takes: a name with a sign that nothing shows, such as a control character, a letter without a width, one for private use or one that Unicode does not have. Such a name could change what a terminal shows, or look like another limit. The recordings have none. A test gives odd input to the code of rc.1 and finds no other case.

**One person has 1 GiB.** Without a limit, one signed-in person could fill the store for everybody. The limit is a constant, `usage.MaxRoom`, for reports and project records together, and counts what SQLite needs for them at most, with the indexes. For most reports that is more than half as much again as it really needs. Nothing old is dropped to make room. A request that needs more is refused as a whole, like one for a full store, so rc.1 keeps its reports and tries again. A repeat, and numbers that grow, need no more room and still count when they come by themselves. rc.1 sends its oldest reports first and in one request, so behind one that does not fit the others wait too. Its queue has 10,000 places for each address, and then it drops reports: first those that are settled, then the oldest that wait. So the Cloud loses nothing, but a room that stays full for long does lose reports on the computer. Only a purge of the person makes room today. The log names the person by their id, and `Reports.Rooms` tells an admin how much each person has left.

**Bodies share 64 MiB**, and one person has 16 MiB of it at most, which is two of the largest. The aim is that the process stays below 512 MiB with that; it is measured and not enforced. A test starts a server as its own process, lets 24 people send 8 MiB at once in eight shapes, among them one long name and lists of millions of parts, and asks the system for the most memory that the process had. On a Mac with two processors for Go that was 190 MiB, without the memory that the database needs for the one write that runs. More processors can read more at once: a body of 8 MiB needs up to 24 MiB while it is read, for itself and two copies of a long name, and the memory can grow to twice what is in use before the collector runs. That makes 384 MiB for all. A request takes its part, by the length that it names, after the guard knows who sends it and before a byte of the body is read, and gives it back with the answer. Without room it waits for 5 seconds. rc.1 waits 30 for an answer.

**What counts once.** A report is the person of the credential and the id in the report. A project record is one series: person, installation, session, service, model, day, project, membership, repository link and run of the clock. Two computers are two series.

| Fact | Never changes | Grows |
| --- | --- | --- |
| Activity | day | nothing |
| Limit | everything but the time of reading | the days on which it was read |
| Tokens | service, account, day | the numbers |
| Project record | the series, account, sample | the numbers, the time covered |

Of growing numbers the largest whole snapshot counts, and two are never mixed. A copy that changes what never changes sets the fact aside: it is in no sum, and is counted as set aside. The result is the same in every order. Reports and project records are about the same work, so no answer adds them together.

**When a project record is accepted.** All its work lies inside that membership and inside that link, by the Cloud's dates, and ended at most 7 days ago. What was accepted stays. It is accepted again only with numbers and a time that are inside what is kept. Records need no operation id: a repeat is safe by its series, and gets a new verdict.

The computer dates its work by one answer of the Cloud, the sample: the Cloud's time in it, the name of the run of the Cloud's clock, and how long the request took. The times of a record are lengths of time since that answer, by a monotonic clock, so setting the calendar changes nothing. This gives an earliest and a latest time for each moment. They allow for a slow answer and for a clock that is wrong by one part in 2,000, which is 43 seconds in a day, for both clocks together. The earliest start and the latest end have to be inside.

A run is the time in which one sample holds. The daemon has to end it when the program starts again, when the computer slept, when its calendar and its monotonic clock moved apart, after a new membership or link, and when the Cloud asks for a fresh sample. After a new membership or link, work dated by an older sample would seem to begin before it. The numbers of each run begin at zero, because the runs are added up. Work until the next answer of the Cloud has no project record. Reports go on as before.

**When the Cloud's own clock jumps.** The dates that the Cloud writes never go backwards. While the Cloud runs, all of them come from one time: the time of day at its start and what has elapsed since. The sign-ins go by the same one. A correction of the clock by some seconds changes none of them. This is one rule for all of it: the time by which work was accepted, and the start and the end of a term as admin, a membership and a link. A change of rights that is made while the clock is not after the latest date gets a date one millisecond after that. An acceptance is a lower bound for later dates, and two can share a millisecond. So every change of rights is dated after all work that was accepted before it, and nobody keeps a right because of a wrong clock. A request that changes nothing moves no date. While the clock is behind the latest date, nobody knows the time. Then the Cloud gives no sample and accepts no project record, and the computer keeps its records and sends them again. The entry in the audit for each reading takes a date too, so for a moment the same happens when very many people read at once. It was not seen at 50 readings a second, and once in 800 questions, for 29 ms, at 145.

The time in a sample is not written, and work that a computer dates by an answer from before a jump can still be wrong. So each run of the Cloud's clock has a name, a random one that no caller can choose. At each start, and when it noticed a jump, the Cloud compares its time of day with the time that has elapsed since the run began. The computer counts that also while it sleeps and while the Cloud is stopped. When the two moved apart by more than 30 seconds, and after every boot, the run ends at the latest date from before, and another one begins before anything gets a date. A time of day that only looks plausible is no evidence. An ordinary restart of the Cloud keeps the run, so it costs no work. A computer that does not name its boots, as some containers, gets another run at each start, because nobody can tell there. A run in which no date was written is forgotten when the next one begins, because all of its work is `stale` in any case. So a server that starts again and again does not fill the store. Work that may have ended after that is `stale`, and the computer needs a fresh sample. Earlier work still counts, and so does a repeat. So any two times that the Cloud used in one run agree to within a minute, also when it was fast at one start and slow at the next. Less than that is not noticed. Work within that minute of a move can then get to the wrong side.

A clock that was once far in the future leaves a latest date there. After it is set right, the time is unknown until an operator acts, and until then no project record is accepted. Nothing repairs this by itself, because the wrong dates may already decide who sees what. The log of the server says so, with the date. The operator needs a command for this, which does not exist yet.

| The Cloud checks | The Cloud cannot check |
| --- | --- |
| Work is not after now | That the computer's clock ran without a break, and how exact it is |
| One series has one sample, or it is set aside | That the sample is really an answer that it gave, that its length is true, and that all series of a run have the same |
| The day is the one that the sample gives | That the work was done at all, in that repository and with that account |
| The request took a minute at most, and the run 31 days | That the numbers began at zero in each run, and that the same work does not come again under another run or another computer |

This is enough while all numbers are what a person says about their own work.

So a daemon that goes on with an old sample after a sleep would date its work too early, and nothing would show it.

Work after now and late work are judged by the bound that is better for the computer, so a slow answer is no reason to refuse. The Cloud finds work under its own day. That day is an estimate, because nobody knows how long the answer was on its way: work soon after midnight can have the day before. No right goes by it. A personal report has the day of the computer, which can be another one. The day of the computer's calendar is in no record. The computer rounds the times of a record down to whole milliseconds, so the last work of a day stays in that day, and the latest time allows for it.

**Who sees what.** Each question has the filter of the rights. The store puts it into its query, and the rules apply it again before they add up. The sum of a project has the work that somebody sees for their role: for a Platform Admin all, for a Project Admin that of everybody that began after the start of their present term. Work of the same millisecond is left out, because it can be from before. Their own earlier work is listed and not in the sum. Members get no sum.

**An answer is added up while it is read.** The rows of a page are read one person after the other, in the order of their ids: those on the page and one more. Of a person only what is in the answer stays in memory. That is the sum for each service and account, the days, and the highest reading of each reset of a limit, because which resets are nearly the same is known only at the end. SQLite adds up the total over everybody, 10,000 rows at a time, because it sorts the rows of one sum in memory. One page and its totals are read in one transaction. What is kept has two limits of 16 MiB: one for the sums of a person or of a total, and one for the readings of a person. The second one is held against what is left after the same resets are joined. So the order of the reports never decides whether there is an answer. A row of the page keeps nothing of what was joined into it. Over it, and when one row does not fit into an answer, the question is `invalid` and names the period. There is never a part of an answer. So one person who sends very many limits with other names can make a long period unreadable for an admin until they ask for a shorter one.

A test measures the process with 400,000 reports. The first form of this kept all reports of the period and needed 370 MB more for one page. Now it is about 55 MB, of which up to 32 MiB is SQLite's cache. On an Apple computer with two processors for Go, one page about a year of 500 people with 700,000 reports, which is four a day for each, took 0.7 seconds, and one about their 70,000 project records 0.15 seconds. The time grows with the reports: by that, five million would take about 5 seconds, which nobody measured.

**One list at a time.** A list like that must not hold up anybody's sign-in. So lists of usage have a connection of their own for reading, and one of them is read at a time. The others wait for their turn before they read anything: each person with one question at most, and for 5 seconds at most. The wait has an end, but no strict order: somebody who asks later can get a turn before one who waits. After that the answer is `unavailable` with a hint to ask again in 5 seconds, which the SDK does by itself. Whoever leaves gives the turn back, and a question that has become too large ends at once. A sign-in, a report and the check of the health do not wait for a list: while a page over 400,000 reports was read, for 0.8 seconds, the slowest of the other questions took under a millisecond. One page stays one transaction, because a total from another moment than its rows would be wrong. For 500 people this means: while an admin reads a year, with five pages of 100 people, another one waits for the page that is being read, and can go on between two pages. With so many reports that one page takes over 5 seconds, the second admin can be told to try again. The price is a second cache of up to 32 MiB.

**The options that lost:**

- To use `internal/usage/report` itself. It reads everything for each question, and it is for one week and one file. It is the measure instead: a test compares the two on random facts. Only names over 320 bytes and numbers over 2^50 count here and not there.
- To let the first copy win when two contradict each other. The result would depend on the order.
- To send times of the calendar and how it differs from the Cloud's. When somebody sets the calendar in between, work moves to another project.
- To begin another run at each start. Each update of the Cloud would lose the work since its last date of everybody who was offline.
- To compare the runs of the Cloud's clock wherever two dates are compared. Every question about rights would need it, and one that forgets it shows too much.
- To allow some minutes around each interval. That would let work from before a membership in.

## Consequences

A report that is refused is lost on the computer as well. So the rules refuse only what can never be right.

A limit whose reset is not after the hour of its reading is refused, as the local report does, because the sums have to be equal. A computer whose clock is some seconds fast can lose such a reading when the hour changes.

The work of an admin who is not a member of the project does not count for it. To appoint an admin adds no membership, because no change of a role is part of another one. An admin who works in the project adds themselves as a member.

A person can send other numbers than they used. Nothing here notices that.

Another person's series that began before somebody became admin of the project stays hidden from them, also its later part.

A store has to pass `internal/cloud/usage/usagetest`.
