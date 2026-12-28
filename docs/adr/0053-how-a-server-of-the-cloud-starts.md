# 0053: How a server of the Cloud starts, and who gets through

Status: accepted

## Context

A server of the Cloud needs settings, a key for its receipts ([ADR 0048](0048-how-the-cloud-keeps-its-data.md)) and an address that computers can reach. A route that somebody forgets to protect would show data of an organisation. Nothing of the Cloud may change a herdsman that does not use it.

## Decision

**It runs only when somebody runs `herdsman cloud serve`.** The command says that it is a beta. No other command, the daemon or `herdsman web` reaches the packages of the server, and a test checks it. Neither verb installs a service.

**`herdsman cloud init` makes the folder in an order that can be stopped anywhere.** The data comes first and the settings last. A folder without settings is not served, and the next init ends the work. It needs the same receipt key for that. The settings are the address, the client id at Google, the domain and the email of the first admin. None of them is a secret, and init refuses the secret of the client in the place of its id. An unknown setting stops the start.

**The receipt key is given like the master key** ([ADR 0052](0052-where-the-keys-of-the-cloud-are.md)): in a private file outside the folder, or behind an open descriptor. It is a key of its own, because the master key can be changed and this one cannot. Init does not make it, so it never has to show or store one.

**The server speaks plain HTTP on a loopback address.** For any other address the owner has to say with `--behind-proxy` that a proxy with HTTPS is in front of it. The server cannot check that.

**Everything is checked before it listens:** the settings, the key, the data, the clock and the rule of each route.

**Each route names its rule, or the server does not start.** A rule is one of three: open, with the reason; a person who is signed in, with the actions that the use case asks the rights for; or a usage report, with its action. The routes are fixed when the guard is made. A route is one method and one exact path. Everything else gets the same "not found, or not yours". The guard only says who asks. The use case decides in its transaction what that person may do.

**A trouble that can pass is a 503 with a time to wait,** also when a handler fails. Some senders drop what they have at a 500.

**The log has names that are ours:** the route, its rule, the status, the time taken and a word for a refusal. The path that was asked, the address of the caller, the token, and the text of an unknown error are not in it.

**The server ends itself when the clock has been wrong for five minutes.** After a jump only a new process can know the time again ([ADR 0049](0049-how-people-sign-in-to-the-cloud.md)). The host starts it again.

## What lost

- **HTTPS in the server.** It needs certificates that are renewed while it runs. Hosts have a proxy for that.
- **A receipt key that init makes and puts beside the data.** Whoever has a copy of the folder could then write receipts.
- **Paths with patterns.** They can overlap, and then the order decides which rule counts.
- **`/readyz` that asks the database each time.** Everybody can call it. It gives the result of a check that runs every 10 seconds.

## Consequences

Whoever loses the receipt key cannot open the installation.

A host has to start the server again when it ends with an error.

At most 512 connections are open, and a request has 60 seconds. An answer that stays open longer has to set its own time.
