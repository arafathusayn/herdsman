# How the rights of Herdsman Cloud are checked

This page is for whoever writes a store, a use case or a handler. [The table](rights.md) says who may do what, and [ADR 0046](../adr/0046-the-cloud-s-rights-are-one-table.md) says why it is built this way.

## What a decision looks at

- **Who.** The person, their roles and their connections are read again for each question, in the transaction of the request. Somebody who was removed has nothing, and neither has a sign-in that is not newer than the end that an admin set.
- **What.** Each type of data needs certain facts: owner, projects, time, the exact link, or the item at the tool. When one is missing, the answer is no, for one row and for a whole list.
- **An item at a tool** is named by tool, workspace, the link of its list to the project with that link's generation, kind, id, and version. A connection is named by its account and generation. A list or a key that went and came back is another one.
- **A list belongs to one project at a time.** When the store shows two, nobody gets the list or its tasks.
- **Usage** belongs to the one project that was decided when it arrived. What is linked today plays no part.
- **Time.** All times are in milliseconds. Work counts for a Project Admin when it began after their role did. Work of the same millisecond does not.

## The four ways to ask

| Way | For | It ends |
| --- | --- | --- |
| `Open` | Reading one thing, or the rows of a page. Refuses every action that changes something | With the guard |
| `Filter` | The conditions of a query, before it counts, sorts or cuts into pages | With the guard |
| `Permit` | One change of one link, pair or item. The writing transaction reads the thing again and compares all of it | After one use, or when the revision of the rights or a connection changes |
| Cursor | Going on in a list | When the person, sign-in, connections, question, table or installation is another one, or when in one of the projects that were asked for a role, a link that the list is made of, or an item changed. Not when a tool gave no clear answer |

## What the code around it has to do

These are demands on code that is not written yet, or not joined to the rights yet. Nothing in the package can notice when one of them is not met. Each needs a test where it is built.

- **Sign-in:** check token, family and the 24 hours before the guard is made, and again when a job is sent out, when its result is stored and when an answer leaves.
- **Answer:** a new guard, and a new question to the tools, for each page and each part of a feed.
- **Page:** `OpenAll` gives an error when something could not be read or recorded. Send no page and no cursor then. After such an error the guard refuses everything.
- **Question:** give a cursor the projects of the query itself, from the same value that the query is built with. Too many only end it early. When one is missing, a change in that project goes unnoticed.
- **Answer about a person:** who is a Platform Admin is asked for with `rights.read`. Leave it out for everybody who may only read the name.
- **Store, facts:** take owner, projects, time, link and item from the row itself, never from the request. Give all links that hold now, or an error. Check them with the ontology before they are written.
- **Store, one at a time:** it must provide the indexes `link_one_project_of_a_list` and `link_one_person_of_an_account`, one writer, a date for each change that is later than that of every change before it, and a new revision in the same transaction as each change that rights depend on.
- **Store, change:** end or make exactly the link that the permit names. Somebody who comes back gets no old role. A change of a membership leaves the appointment alone.
- **Store, items:** another number from `Seen` when an item clearly came or went for a person, and only then.
- **Audit:** keep a refusal although its transaction is undone. When the audit cannot be written, the answer is no.

## Open

The writer of a task that still waits to be sent will see their own draft. Such a draft is no task in this table yet. Its row comes with the drafts.
