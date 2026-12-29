# 0046: The Cloud's rights are one table

Status: accepted

## Context

Herdsman Cloud has data about people: who worked on what, and how much. A mistake in who may see it cannot be taken back. Rights depend on more than a role: on the project, on whose data it is, on when a Project Admin got the role, and on what a person may read at the task tool.

Three sources shaped this: the paper on [Cedar](https://arxiv.org/abs/2403.04651), the paper on [Zanzibar](https://www.usenix.org/conference/atc19/presentation/pang), and [NIST SP 800-162](https://doi.org/10.6028/NIST.SP.800-162).

## Decision

All rights are in `internal/cloud/access/rights.txt`: each action, the kind of data that it is about, one answer for each role, and the channels. Go code reads it, and [a page](../cloud/rights.md) is written from it. The answer is no unless a cell says yes, and a rule that forbids wins. The loader refuses the whole table for a name that it does not know, or an action that is missing.

Nothing else decides. The package has the table, the decision and the types below. The store and the handlers that use them come later, so what is said about those is a demand on them and not a description.

A use case asks a `Guard`. It belongs to one person and one transaction, and it reads the person's rights again for each question. A store must return data only `Sealed`, and `Open` needs an action and a decision for exactly that thing. A method that writes must take a `Permit`, which exists only after a yes. It is for one person, one action and one exact link, pair or item, works once, and names the revision of the rights and the person's connections. The transaction that writes must read the thing again and give it to `Permit.Check`, which compares all of that and decides again. It does not read the thing itself. An action that changes something never opens data. The person who is refused gets one reply for everything, and each refusal is recorded. Without an audit nothing is allowed.

Links, connections and items are told apart by a generation, so that this does not depend on a clock. A list belongs to one project at a time. Which project a record of usage belongs to is decided once, by the rules of usage, and not from today's links.

What a task says is shown only to somebody in the project, when the task tool has just given that very item to their own key. This counts for one answer. Admins are no exception. A place in a list or a feed is encrypted together with the person, their rights, the question with its projects, the links that the list is made of in those projects, the table and the epoch of the installation, so it ends when one of them changes. It is not bound to the revision of all rights, which would end it with each change of other people, and show that there was one.

Each action in the table says whether it leaves a receipt: a change of rights, an end of access, a removal or a deletion, none of which may come undone when somebody goes back to a copy.

| From | Taken | Left out |
| --- | --- | --- |
| Cedar | No by default. Forbid wins. The order of rules does not matter. A schema that the rules are checked against. A second evaluator, which the tests compare with every answer. Printing the rule that decided | The language itself, and its proofs by machine. The table is small enough to ask every question. Checking against the schema is optional there; here a table that fails is not used |
| Zanzibar | The "new enemy" problem: an old right must not be applied to new content. So the question, the read and the write see one state | Its tokens for consistency and its caches. One database needs neither |
| NIST SP 800-162 | Subject, object, action and environment as the four inputs, where the environment is the channel. The review of who may do what before anybody asks, which the page is | Rules that admins write, attributes from other systems, and several places that decide |

**The option that lost:** checks in each handler, which is the usual way. A handler that forgets one gives no sign of it. A policy engine as a library lost too: it would be a large dependency for some forty rows, and it cannot stop a handler that does not ask.

## Consequences

A new action needs a constant, a row, a line in the second evaluator of the tests, and a line in the list of decisions, which says who decided it. The tests fail until all four are there.

Rules that admins write are not possible. They would need the loader to read a second table, and the promises that it checks now hold for that one too.

Nothing here compares the table with the addresses that the server really answers. Such a test has to come with the first handler, because an address that is missing in both lists is noticed by neither.

The type system does not stop a store that puts the wrong resource on its data, or that counts without the filter that it was given. Tests of the store have to show that. [How the rights are checked](../cloud/rights-detail.md) lists what the code around the package has to do.
