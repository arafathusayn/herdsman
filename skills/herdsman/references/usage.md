# Usage reports: setup, status and doctor

herdsman can report to the user's organisation how much they use their agents. It is off until the user sets it up. This subcommand needs no route and no Herdr pane: skip the preconditions and the interview.

| Action | What to do |
| --- | --- |
| `setup` (default) | The steps below. |
| `status` | Run `herdsman usage doctor --json` and say in plain words whether usage is reported, for which organisation, whether somebody is signed in, and the command for what is in the way. Some sessions are not counted; `herdsman usage status` lists them. For that and the full view, tell the user to run it in their own terminal. |
| `doctor` | Run `herdsman usage doctor --json` and explain each check whose `state` is `failed`: its `detail`, its organisation, and its `next` command. Without a `next`, the `detail` says what to do. A `skipped` check could not be looked at yet; name it only when it has a `next`. Exit code 1 means that a check failed, not that the command broke. |

`status` and `doctor` change nothing. Doctor sends each address one empty request, without the user's sign-in and without a report.

## Setup

1. Run `herdsman usage doctor --json`. When its `ok` is `true`, say so and stop.
2. Before the first command, say in one sentence what is collected: the days on which they start an agent, under their work sign-in, and how much of the limits of the organisation's own accounts is used, but no prompts, code or file names. Take the first failed check. Give the user its `next` command, exactly as it is, to run in their own terminal, and say in one sentence what it is for. Then wait until they say that it is done.
3. Run `herdsman usage doctor --json` again, and go on with step 2 until `ok` is `true`. When the first failed check is the same as before, with the same `org`, `address`, `detail` and `next`, show the user that text, and stop.

Most often it is one of these two:

- Nothing is set up: `herdsman auth setup`. It asks for what it needs and then signs the user in. When their administrator gave them a whole line, they run that one:

  ```
  herdsman auth setup --domain <domain> --client-id <id> --endpoint <url> --company-accounts <accounts>
  ```

- Nobody is signed in, or the sign-in has ended: `herdsman auth login --org <name>`, with the name from the check.
- The detail says that herdsman tries again by itself: the user waits for that, about an hour, and then looks again. Do not suggest a new sign-in before. Reason: it deletes the reports about the user's own account that still wait.

An administrator who wants the same setup for others passes that line on. `herdsman auth setup` prints it, and it holds no secret. A user with several organisations runs it once for each.

## Rules

- The user runs `herdsman auth setup`, `herdsman auth login` and `herdsman usage personal on` in their own terminal. Never run them, and never answer their questions for the user. Reason: they decide where reports about a person go.
- Never write `[usage]`, neither in a file nor with `herdsman config set`. The user runs a `next` command that changes it. The same goes for a command that installs or updates a program or unlocks the keychain.
- Never ask for a secret, a password or a token, and never read the keychain. When the user pastes one, do not repeat it and do not store it; tell them to replace it at the provider, because it is in this conversation now.
- Reports about the user's own account are their own choice, and off. Say once that `herdsman usage personal on <service>` exists, and do not recommend it.
- When the user asks for more about what is reported, tell them to run `herdsman usage show` in their own terminal: it prints all that waits.
- Never run `herdsman usage status`, `herdsman usage show` or `herdsman auth status` yourself, also not when they are a `next` command, and do not ask the user to paste what they print. Reason: they show the user's email or whole addresses, and an address can hold a key.
