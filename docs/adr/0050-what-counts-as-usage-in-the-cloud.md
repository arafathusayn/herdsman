# 0050: What counts as usage in the Cloud

Status: accepted

## Context

Herdsman 1.0.0-rc.1 is released and sends usage reports as OTLP logs. Only the address in its settings can change. A recording of that program shows that it drops reports for good after some answers and keeps them after others. The same report can come many times, with larger numbers, late, and in any order.

Its reports name a person and no project. Work in a project needs records of its own, and both the people and the repositories of a project change.

## Decision

`internal/cloud/usage` has the rules, and `internal/cloud/adapter/otlplogs` reads the requests of rc.1.

**What the Cloud answers.** Whatever can pass is a 503 with a time to wait.

| Cause | Answer | What rc.1 does then |
| --- | --- | --- |
| Reports are kept, or were kept before | 200, `{"partialSuccess":{}}` | marks them as sent |
| Some can never be right | 200 with their number, after the good ones are kept | sends halves until it knows which; drops only those |
| Store full or locked, panic, stop, body that breaks off | 503, `Retry-After: 30` | keeps all, tries again after 30 seconds or more |
| Cloud not there: connection cut, 502 or 504 of a proxy | none of ours | keeps all, tries again |
| No valid token | 401 | keeps all, renews the token once, then tries once an hour |
| No access any more | 403 | keeps all, tries once an hour |
| Body that is no logs request | 400 | sends halves, then drops; it cannot write such a body |
| Over 8 MiB or 1,000 records | 413 | sends halves until they fit |
| Anything else | never sent | 500 would drop all reports of the request |

rc.1 puts at most 100 reports into a request. All parts have a known length, except the names of a limit and of a plan, which it takes from the AI tool. With plan names of up to 13,000 bytes, every request fits. A larger one is split. Only a single report over 8 MiB would be lost.

**What counts once.** A report is the person of the credential and the id in the report. A project record is one series: person, installation, session, service, model, day, project, membership and repository link. Two computers are two series.

| Fact | Never changes | Grows |
| --- | --- | --- |
| Activity | day | nothing |
| Limit | everything but the time of reading | the days on which it was read |
| Tokens | service, account, day | the numbers |
| Project record | the series, account | the numbers, the time covered |

Of growing numbers the largest whole snapshot counts, and two are never mixed. A copy that changes what never changes sets the fact aside: it is in no sum, and is counted as set aside. The result is the same in every order. Reports and project records are about the same work, so no answer adds them together.

**When a project record is accepted.** All its work lies inside that membership and inside that link, by the Cloud's dates, and ended at most 7 days ago. What was accepted stays.

The record says how the computer's clock stood to the Cloud's at one answer: the computer's time before and after, and the Cloud's time in it. That gives an earliest and a latest time for each moment. The earliest start and the latest end have to be inside. So a wrong clock costs nothing, and a slow answer can only make the Cloud more careful.

**Who sees what.** Each question has the filter of the rights. The store puts it into its query, and the rules apply it again before they add up. A sum is there only for somebody who may see more than their own work.

**The options that lost:**

- To use `internal/usage/report` itself. It reads everything for each question, and it is for one week and one file. It is the measure instead: a test compares the two on random facts.
- To let the first copy win when two contradict each other. The result would depend on the order.
- To allow some minutes around each interval. That would let work from before a membership in.

## Consequences

A report that is refused is lost on the computer as well. So the rules refuse only what can never be right.

A person can send other numbers than they used. Nothing here notices that.

A series that began before somebody became admin of the project stays hidden from them, also its later part.

A store has to pass `internal/cloud/usage/usagetest`. Handlers for the two rows with 401 and 403, and for project records, are not part of this.
