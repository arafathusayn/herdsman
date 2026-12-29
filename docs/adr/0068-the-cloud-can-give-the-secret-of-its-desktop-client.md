# 0068: The Cloud can give the secret of its Desktop client

Status: accepted

## Context

A person signs in at a Cloud with the organisation's own client at Google, of the type Desktop app. Google wants that client's secret with the code, also from a program on a computer. So each person needed the client's file or had to type the secret, although the address of the Cloud says all the rest. The contract said that the secret is never in an answer.

A secret that every computer has is hard to keep. But as long as it is given out by hand, a stranger does not have it.

## Decision

**The server can give the secret, and the owner has to turn that on.** `herdsman cloud serve --terminal-client-file <path>` names the file from Google's console. It is read like the file of the client for browsers ([ADR 0061](0061-how-a-browser-signs-in-to-the-cloud.md)): private, outside the folder of the installation, at each start. The secret is in no setting, database, backup, argument or log.

**It is only ever the secret of the Desktop client.** The file may have that client and nothing else, and its id has to be the one in the settings. A file with a client for browsers is refused, whatever else is in it.

**The secret comes with the challenge, to whoever asks for it.** A caller names the client in `BeginSignIn`. `Describe` does not have the secret, and neither does an answer to an older program. That keeps it out of places where nobody expects it. It protects nothing: everybody who can reach the server can ask.

**One source for one sign-in.** With `--client-file` the secret comes from the person, also when the file has only an id. Without it the daemon uses that of the Cloud, and asks the person only when the Cloud gives none. This is settled before the browser opens. The secret is sent only when Google demands it, and after a refusal no other one is tried, so a wrong file is not hidden by a good one. When Google refuses the secret of the Cloud, the message sends the person to the Cloud's admin.

**Phishing gets easier, and that is accepted when the option is on.** The secret alone lets nobody in. But with it a fake program can show the organisation's real page of Google. A person who is tricked into signing in there may let the attacker into the Cloud as themselves. Before, that took the client's file. PKCE and the nonce do not help, because the attacker began the sign-in. The guide tells people to sign in only when they started it themselves, with the address of their own Cloud. It tells admins to keep the client Internal and for Herdsman Cloud only, and to leave the option off when the risk is too high.

## What lost

- **The server exchanges the code itself.** The secret would stay there. But every renewal of every person would go through the server, and Google's refresh tokens with it.
- **Terminals sign in through the pages of the Cloud.** No computer would need anything of Google. But the renewal without a browser would need refresh tokens on the server.
- **The secret in `Describe`.** Every program that asks what is at an address would have it, and the message would lose its form in the JSON of the Go SDK.
- **The secret in the settings.** It would be in every copy and backup.
- **Trying the other secret after a refusal.** It would hide which one is wrong.

## Consequences

People need only the address. An older herdsman asks for the secret as before, and so does a new one at an older server.

A computer keeps the secret that it signed in with, because the renewals need it. After the secret is replaced at Google, people sign in again.

A restored installation needs the option again, because the backup does not have the secret.
