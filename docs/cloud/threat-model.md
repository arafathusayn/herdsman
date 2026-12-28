# Threat model of Herdsman Cloud

No released command serves Herdsman Cloud. Only the rules for rights and for [sign-in](../adr/0049-how-people-sign-in-to-the-cloud.md) exist so far, without a server, so most other controls are **open**: decided, but without code and test. [All threats, border by border](threat-model-detail.md), has the control and the test for each. The [threat model of herdsman](../threat-model.md) covers the program on a person's own computer.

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
| Somebody reads what is not theirs, or learns that it exists | One table of rights, no by default. One reply for every refusal. Lists and totals are filtered by the same rules | Tested in the rights. Open: that every handler asks, and that every query uses its filter |
| Somebody raises their own rights | Each change of rights is an action of its own, and a permit names the exact link | Tested for the table. Open: the store that writes |
| **A removed person goes on** with a token, a job or an open answer | Rights are read for each question. An end of access also ends sign-ins | Tested in the rules, with the 24 hours and open answers. Open: jobs, and the server that asks |
| **A renewal token is stolen** | It works once. When it is used again, its whole family ends, and after 24 hours the person proves themselves at the provider again | Tested in the rules of sign-in. Open: the server |
| **A hostile Cloud server** uses a person's Google token elsewhere | The token is bound to the address that it was made for | Tested in the rules of sign-in. Accepted for 1.0.0-rc.1: its token has no such mark, and can only add that person's own usage |
| **A copy of the database is put back**, and a removal, a purge or a lost role is undone | The server starts closed, with a new epoch. It opens after a receipt archive outside the server has repeated each later change | Open; a cursor of an older epoch is refused and tested |
| **The disk is full**, and nobody can be removed | Space is kept free for changes that take something away | Open |
| An access key leaks | Encrypted, not in a backup, never shown again, and sent only to the tool's own host | "Never shown" is tested in the table. Open: the rest |
| **The task tool misleads the Cloud**: a redirect to another host, an item of another list, a forged webhook | No redirect is followed with a key. Items count only for the list that was asked for. A webhook only causes an earlier read, and is off by default | Open; an item of another list opens nothing, which is tested |
| **Purged data comes back** from the tool, or stays in an older backup | Marks of what was purged are kept, and refuse it. Backups expire after 30 days, and the purge says so | Open |
| A comment tells an agent to give away secrets | No task starts an agent. A person does, after they could read the text. The agent gets no key and no more rights than that person | "No agent" is tested in the table. Open: the marking of outside text |

## What nothing here prevents

- A Project Admin can add any person and any repository to their own project, and from then on sees that person's work in that repository. Earlier work, and usage from before their role, stay closed.
- An agent that a person starts can follow a hostile text, with that person's rights on that computer.
- The Cloud believes what a task tool says about who may read an item, and what a person's computer says about when work was done.
- What somebody has read or copied cannot be taken back. People who may see different things can tell each other.
- How long an answer takes may differ between a missing thing and a hidden one. It has not been measured.
- A Platform Admin sees all usage, people and projects, and that connections exist. They see no keys. They see a task, a comment or an older version only as anybody else does: in the project, and with their own access at the tool. But they can add themselves to a project, and the audit shows that to the other Platform Admins only.
