# 0040: The daemon owns the sign-in

Status: accepted

## Context

Usage reports carry the name of the person who sends them, so that person signs in with a work account. The sign-in gives a refresh token, which is worth stealing. The command line, the daemon and later the sender all need to know who is signed in, and a report may never go out under somebody else's name.

## Decision

The daemon runs the whole sign-in: the port for the browser's answer, the exchange of the code, the checks of the token, the keychain and the database. The command line opens the browser, waits, and brings a client secret when the provider demands one. No call of the daemon takes a person from its caller, and none returns a token.

`internal/identity` has the rules and owns the interfaces. The provider (`oidc`) and the keychain (`keyring`) are packages beside it, which only the daemon joins.

The refresh token is one item of the system's keychain, together with the person and the client that it is for. The database has the person. Each sign-in has an ID, which is made before either is written, is in both and stays the same when a token is renewed. The two cannot change in one step, so an item that is not of the sign-in in the database, or that has no ID, is not used: the person signs in again, and what waits for them stays. The daemon compares the two when it starts, before it collects anything. A keychain that does not answer ends nothing: it is asked again later, and until then nothing is collected. A sign-in that the provider ends stops in the same way. A later sign-in or a sign-out overtakes one that is still waiting, and so do settings that name another provider or client.

When the keychain cannot delete an item at a sign-out, the database remembers the name of the organisation, and nothing about the person, until the item is gone.

`herdsman auth setup` does everything in one line of options. It asks only for a required option that is missing, and then prints the line for others.

## Consequences

A machine without a working keychain, such as a server that is reached over SSH, cannot sign in.

A sign-in needs the daemon to run.
