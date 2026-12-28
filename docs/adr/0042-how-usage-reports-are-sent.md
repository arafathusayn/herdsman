# 0042: How usage reports are sent

Status: accepted

## Context

Usage reports wait in one queue for each address, and have to reach addresses that can be slow, wrong or away for days. A report must not be lost by that, must not go out twice as two facts, and must not go to anybody after the settings or the sign-in say otherwise. The person has to be able to see all of it, and herdsman must not get slower or harder to stop.

## Decision

The daemon has one sender for each address. They do not wait for each other. A sender sends up to 100 reports in one request, as OTLP logs in JSON, with the ID token of the person who is signed in for that organisation. It follows no redirect.

A report is marked as sent only after the address said so. A daemon that ends in between sends it again. Each report has a fixed `event.id`, so the receiving side can drop the second one.

What the address answers decides what comes next:

- Taken: the reports are marked as sent. When it rejects some of a request without saying which, the sender halves the request until it knows them.
- A success that is cut off or cannot be read: nobody knows what was left out, so the reports stay. The sender stops, because the same request would get the same answer.
- A token that is not accepted: one more request with a new token. If that is refused too, the sender stops.
- Not allowed, a wrong address or a redirect: the sender stops.
- It cannot take reports now (408, 429, 502, 503 or 504), or there is no answer: the sender waits, from seconds up to 15 minutes, or as long as the address asks, up to a day.
- Any other error: the reports are marked as refused and not sent again, as OTLP demands. When the request itself is what is wrong (400, 413 or 422), the sender halves it first, so that one bad report does not take the others with it.

A sender that stopped keeps its queue and tries one request an hour, as nobody tells the daemon that the other side was repaired. A new sign-in lets it try at once.

The settings and the person are looked at again after the token was fetched, right before a request. When they change while a request is under way, the daemon ends that request as soon as it sees the change. A new sign-in, also of the same person, a sign-out and the end of a sign-in end it at once, before the keychain is cleaned. A sign-in that has ended gives no reports out, and they wait for the next sign-in of the same person. A service that leaves the settings takes its waiting reports with it. When the person signs out or somebody else signs in, all reports of the one before are deleted, sent ones too.

The settings file is read beside those who need it, and nobody waits for it for more than two seconds. While it does not answer, nothing is reported.

The end of the daemon does not wait for an address or for the settings file, and waits for the keychain for three seconds at most.

`herdsman usage show` prints all that waits, and `herdsman usage status` says what is in the way and what to do. The reports about the person's own account are off for every service. Only a typed yes at a terminal switches them on. The daemon checks that the call comes from a person's terminal and from no agent. There is no tool for agents, and the browser cannot do it.

A yes is a stored fact: for one organisation, one service, one sign-in of one person and the addresses that were shown. An address that is added later, another person and another sign-in of the same person get nothing under it, and `herdsman usage status` says that a new yes is needed. A token that is renewed belongs to the same sign-in and needs none. The question carries a revision of the sign-in and the addresses, and the yes is refused when they are others by then. Each new yes starts new totals with new event ids, so nobody gets a total from before they were named.

`herdsman usage doctor` tests an address with an empty request and the token of the sign-in. It is under the rules for a report: only an address that gets the person's reports now is asked, and the settings and the person are looked at right before it. When the person has said yes to addresses and none of those is this one, it gets no token for a test. The answer changes nothing in the queue and does not wake a sender.

To switch the reports about the own account off needs no question and no terminal, so a script of the person can do it, but no agent can. It deletes what still waits about it.

## Consequences

While reporting is off, nobody is signed in or there is no address, there is no sender, no connection and no open port.

A request whose bytes have left the machine cannot be taken back. The daemon looks at the settings file before each request and at each heartbeat, so a request that is under way when the file changes can go on until the next heartbeat.

Each address of an organisation has to accept the same sign-in, and has to check the token itself.

That includes the domain of the organisation. herdsman checks the required claims, such as `hd` of Google, only on the computer of the person who uses it. Whoever gets a token for the same client in another way can send made-up reports with any program. So the receiving side reads the claim from the checked token, refuses or drops what is not of the organisation, and believes nothing about the sender that is in the report. [The example](../../examples/usage-collector/collector.yaml) does this. A Google client for real use has the audience Internal, so that only accounts of the organisation can sign in. External with test users is only for a trial.

The time of the last success and the number of refused reports are kept in memory for the person who is signed in. They begin anew with the daemon and after a sign-out, and are shown while reporting is off too.

A tool reports its use some time after it. So the first number after a yes can hold what was used shortly before it.
