# A server for usage reports

An organisation that wants [usage reports](commands/usage.md) runs a server for them. This page is about one of the two ways: an [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/), a free program that takes the reports and writes them to a file. `herdsman usage report` makes a weekly report from that file. The other way is [Herdsman Cloud](cloud.md), a beta.

[`examples/usage-collector/collector.yaml`](../examples/usage-collector/collector.yaml) has the settings, tested with version 0.167.0 of the `contrib` distribution. The core distribution lacks the parts that check the sign-in. Start from that file: its order and its rules keep a sender from reporting under the name of somebody else.

## What the settings do

- **They check each sign-in.** Every request with reports carries the token of its sender. herdsman checks the domain only on the sender's own computer, so the server has to check it again.
- **They name the sender from the token.** The reports name nobody. The Collector clears every `verified.` name that a sender wrote, and then adds `verified.email` and `verified.subject` from the token that it checked.
- **They keep only your organisation.** A token without the domain gets status 401. A report from another domain is dropped, but still answered with 200, so its sender sees it as sent.

`herdsman usage doctor` also sends one request without a token and without a report, to see whether the address answers. Status 401 is the right answer to it, and shows only that the server is there. Whether the server takes your reports is what the daemon learned from the last ones that it sent.

## Try it on one computer

From a clone of this repository, with Docker. The port is open on this computer only, and the Collector checks the sign-in there too.

```sh
mkdir -p data && chmod 700 data
docker run --rm --name usage-collector --user "$(id -u):$(id -g)" \
  -p 127.0.0.1:4318:4318 \
  -e CLIENT_ID=<client id> -e DOMAIN=<domain> \
  -v "$PWD/examples/usage-collector:/etc/usage:ro" -v "$PWD/data:/data" \
  otel/opentelemetry-collector-contrib:0.167.0 \
  --config /etc/usage/collector.yaml --config /etc/usage/local.yaml
```

`<client id>` is the id of herdsman's client at Google, and `<domain>` the domain of the work accounts, in small letters. In another terminal:

```sh
herdsman auth setup --domain <domain> --client-id <client id> \
  --endpoint http://127.0.0.1:4318 --company-accounts none
herdsman usage doctor
```

Add `--client-file <path>` in place of `--client-id` when the client has a secret. Then start an agent with herdsman. When `herdsman usage status` says that the address took a report, make the weekly report. `staff.csv` has a column named `email`:

```sh
herdsman usage report --events data/usage.jsonl --staff staff.csv --week <yyyy-Www>
```

## For an organisation

- **Change `collector.yaml`** where it says so: the client, the domain, the certificate and the file. Leave `local.yaml` out. herdsman sends only over HTTPS, or to its own computer.
- **The client.** With Google, give it the audience Internal. External lets other people get a token for it too, and then only the domain in the settings keeps them out.
- **Another provider than Google.** Change the issuer and the name of the claim in `collector.yaml`, and give the same to `herdsman auth setup` with `--issuer` and `--domain-claim`. The Collector believes the email address in the token, so the provider has to give out only addresses that it has verified.
- **The file is about people.** It has their work addresses, the days on which they started sessions, how much of company accounts' limits was used, and the token counts of sessions for which the person switched personal reporting on. For Claude those are the accounts that are on no company list. Codex and Antigravity do not say which account they use, so there it is every session that reports. Let few people read it, and delete what you no longer need. To begin a new file, stop the Collector, move the file away and start it again.
- **Several addresses.** Each address of an organisation gets its activity and company reports. Personal reports go only to the addresses that the person agreed to, for that service and sign-in. Every address gets the sender's token too, so name only servers that you trust.
