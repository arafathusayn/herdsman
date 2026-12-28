# 0042: How usage reports are sent

Status: accepted

## Context

Usage reports wait in one queue for each address, and have to reach addresses that can be slow, wrong or away for days. A report must not be lost by that, must not go out twice as two facts, and must not go to anybody after the settings or the sign-in say otherwise. The person has to be able to see all of it, and herdsman must not get slower or harder to stop.

## Decision

The daemon has one sender for each address. They do not wait for each other. A sender sends up to 100 reports in one request, as OTLP logs in JSON, with the ID token of the person who is signed in for that organisation. It follows no redirect.

A report is marked as sent only after the address said so. A daemon that ends in between sends it again. Each report has a fixed `event.id`, so the receiving side can drop the second one.

What the address answers decides what comes next:

- Taken: the reports are marked as sent. When it rejects some of a request without saying which, the sender halves the request until it knows them.
- A token that is not accepted: one more request with a new token. If that is refused too, the sender stops.
- Not allowed, a wrong address or a redirect: the sender stops.
- It cannot take reports now (408, 429, 502, 503 or 504), or there is no answer: the sender waits, from seconds up to 15 minutes, or as long as the address asks, up to a day.
- Any other error: the reports are marked as refused and not sent again, as OTLP demands. When the request itself is what is wrong (400, 413 or 422), the sender halves it first, so that one bad report does not take the others with it.

A sender that stopped keeps its queue and tries one request an hour, as nobody tells the daemon that the other side was repaired. A new sign-in lets it try at once.

The settings and the person are looked at again after the token was fetched, right before a request. When they change while a request is under way, the daemon ends that request as soon as it sees the change.

The end of the daemon does not wait for an address, and waits for the keychain for three seconds at most.

`herdsman usage show` prints all that waits, and `herdsman usage status` says what is in the way and what to do. The reports about the person's own account are off for every service. Only a typed yes at a terminal switches them on, for one organisation and for the addresses that were shown. The daemon checks that the call comes from a person's terminal and from no agent. There is no tool for agents, and the browser cannot do it. To switch it off needs no question, and deletes what still waits about it.

## Consequences

While reporting is off, nobody is signed in or there is no address, there is no sender, no connection and no open port.

A request whose bytes have left the machine cannot be taken back. The daemon looks at the settings file before each request and at each heartbeat, so a request that is under way when the file changes can go on until the next heartbeat.

Each address of an organisation has to accept the same sign-in, and has to check the token itself.

That includes the domain of the organisation. herdsman checks the required claims, such as `hd` of Google, only on the computer of the person who uses it. Whoever gets a token for the same client in another way can send made-up reports with any program. So the receiving side reads the claim from the checked token, refuses or drops what is not of the organisation, and believes nothing about the sender that is in the report. [The example](../../examples/usage-collector/collector.yaml) does this. A Google client for real use has the audience Internal, so that only accounts of the organisation can sign in. External with test users is only for a trial.

The time of the last success and the number of refused reports are kept in memory, and begin anew with the daemon.
