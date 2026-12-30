# Threat model of Herdsman Cloud

`herdsman cloud serve` runs Herdsman Cloud, which is a beta. It joins the rules for rights and for [sign-in](../adr/0049-how-people-sign-in-to-the-cloud.md), the [store](../adr/0048-how-the-cloud-keeps-its-data.md), the commands, the pages, the usage reports and the AI tools. Task tools and outside plugins are not in it yet. The [keys of task tools with the way out](../adr/0052-where-the-keys-of-the-cloud-are.md) and the check of webhooks exist as parts that no program uses. **Tested** means that a test shows it, for those parts by themselves. **Open** means decided, but without code or without a test. [All threats, border by border](threat-model-detail.md), has the control and the test for each. The [threat model of herdsman](../threat-model.md) covers the program on a person's own computer.

**It protects** usage of single people, names of projects and repositories, texts of tasks, access keys for task tools, and the rights themselves. **It trusts** the operator of the server, the Platform Admins, and the identity provider. Whoever can read both the disk and the key material of the server can read everything.

```mermaid
%%{init: {"theme":"base","themeVariables":{"fontFamily":"Inter, ui-sans-serif, system-ui, sans-serif","lineColor":"#64748b","edgeLabelBackground":"#0f172a","clusterBkg":"#f8fafc","clusterBorder":"#cbd5e1","titleColor":"#0f172a"}}}%%
flowchart LR
  H["herdsman on a<br>person's computer"]:::blue
  B["Browser"]:::blue
  A["AI tool"]:::blue
  I["Identity provider"]:::indigo
  T["Task tool"]:::indigo
  P["Outside plugin"]:::indigo
  subgraph C["Herdsman Cloud"]
    G["Sign-in and guard"]:::yellow
    U["Use cases"]:::green
    D["Database<br>and audit"]:::green
    K["Access keys,<br>encrypted"]:::green
  end
  H <-->|"1: usage, tasks"| G
  B <-->|"2: pages"| G
  A -->|"3: read only"| G
  I -->|"4: who it is"| G
  G -->|"decision"| U
  U <-->|"5: one transaction"| D
  K -->|"key"| U
  U <-->|"6: tasks, comments"| T
  U <-->|"7: no keys"| P
  classDef blue fill:#dbeafe,stroke:#2563eb,color:#1e3a8a
  classDef green fill:#dcfce7,stroke:#16a34a,color:#14532d
  classDef yellow fill:#fef9c3,stroke:#ca8a04,color:#713f12
  classDef indigo fill:#e0e7ff,stroke:#4f46e5,color:#312e81
  linkStyle default stroke:#64748b,color:#f8fafc
```

Blue is what a person uses, yellow is where every request is checked, green is inside the server, and indigo is a system that somebody else runs. The numbers are the borders below.

## What matters most

| Threat | What stops it | State |
| --- | --- | --- |
| Somebody reads what is not theirs, or learns that it exists | One table of rights, no by default. One reply for every refusal. Lists and totals are filtered by the same rules | Tested in the rights, and for the calls, pages and lists of the server against the same table |
| Somebody raises their own rights | Each change of rights is an action of its own, and a permit names the exact link | Tested for the table, and for each kind of person with the calls and pages that change something. The store makes such a change only with its audit entry and receipt, which is tested |
| **A removed person goes on** with a token, a job or an open answer | Rights are read for each question. An end of access also ends sign-ins | Tested in the rules, with the 24 hours and open answers, and with the real server and commands. Open: jobs, which do not exist yet |
| **A renewal token is stolen** | It works once. When it is used again, its whole family ends, and after 24 hours the person proves themselves at the provider again | Tested in the rules of sign-in, and with the store that the server uses |
| **Another site uses somebody's browser**: it sends a change, plants a sign-in, or shows a page in a frame | Sign-in with a browser is off by default. The cookie belongs to this host alone, a change needs the Cloud's own origin, a sign-in counts only in the browser that began it, and no page may be in a frame | Tested, with a pretended provider |
| **A hostile Cloud server** uses a person's Google token elsewhere | The token is bound to the address that it was made for | Tested in the rules of sign-in. Accepted for 1.0.0-rc.1: its token has no such mark, and can only add that person's own usage |
| **A fake program has a person sign in** on the organisation's real page of Google, and gets into the Cloud as that person | Nothing here stops a person who is tricked. With `--terminal-client-file`, which is off by default, everybody who can reach the server can get the secret that this takes; without it an attacker needs the client's file. The client is for the organisation's own accounts only (Internal) and for Herdsman Cloud only. A challenge counts once and for 5 minutes, a sign-in ends 24 hours after Google's last proof, and an admin can end it at once | Accepted by whoever turns the option on ([ADR 0068](../adr/0068-the-cloud-can-give-the-secret-of-its-desktop-client.md)). Tested: the option is off by default, and the secret is only that of the Desktop client |
| **A copy of the database is put back**, and a removal, a purge or a lost role is undone | `herdsman cloud restore` begins a new epoch, so every older sign-in and proof is refused. The server starts closed: one admin, whom the operator names, repeats later removals, and then the operator opens it. Decided: a receipt archive outside the server repeats each later change | Tested: the new epoch, the receipts and the closed start. **Open: the archive. Until then a forgotten removal stays undone** ([ADR 0064](../adr/0064-how-a-cloud-is-backed-up.md)) |
| **The disk is full**, and nobody can be removed | Space is kept free for changes that take something away | Tested in the store. A purge that needs more than that space is refused |
| An access key leaks | Encrypted, never shown again, and sent only to the tool's own host | Tested in the vault and in the way out. A backup has no row of a table of secrets, and a table that nobody listed stops it: tested. Open: the vault in the real store |
| **The task tool misleads the Cloud**: a redirect to another host, an item of another list, a forged webhook | No redirect is followed, and no address inside a network is called. Items count only for the list that was asked for. A webhook is signed, and only causes an earlier read | Tested, except for the import of items and what a webhook causes, which are open |
| **Purged data comes back** from the tool, or stays in an older backup | Marks of what was purged are kept, and refuse it. Backups are encrypted, and the operator deletes old ones | The marks are tested in the store. Open: nothing deletes a backup |
| A comment tells an agent to give away secrets | No task starts an agent. A person does, after they could read the text. The agent gets no key and no more rights than that person | "No agent" is tested in the table. Open: the marking of outside text |

## What nothing here prevents

- **Somebody can be tricked into a sign-in that they did not start.** With `--terminal-client-file` a stranger who can reach the server has all that a fake program needs to show the organisation's real page of Google. The secret alone lets nobody in. But a person who signs in there may let the attacker into the Cloud as themselves. People should sign in at Google only when they started it themselves, with the address of their own Cloud. Whoever finds this risk too high leaves the option off and gives out the client's file privately.
- A Project Admin can add any person and any repository to their own project, and then sees the work that is attributed to that project: work that began later, in that repository, for which the person's computer sent a record of the project. When the work fits several projects, the person chooses one, and until then it is in none. Earlier work, and usage from before their role, stay closed.
- An agent that a person starts can follow a hostile text, with that person's rights on that computer.
- The Cloud believes what a task tool says about who may read an item, and what a person's computer says about when work was done.
- What somebody has read or copied cannot be taken back. People who may see different things can tell each other.
- How long an answer takes may differ between a missing thing and a hidden one. It has not been measured.
- A Platform Admin sees all usage, people and projects, and that connections exist. They see no keys. They see a task, a comment or an older version only as anybody else does: in the project, and with their own access at the tool. But they can add themselves to a project, and the audit shows that to the other Platform Admins only.
