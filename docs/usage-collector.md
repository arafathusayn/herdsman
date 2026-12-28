# A server for usage reports

herdsman has no server of its own. An organisation that wants [usage reports](commands/usage.md) runs one: an [OpenTelemetry Collector](https://opentelemetry.io/docs/collector/), a free program that takes the reports and writes them to a file. `herdsman usage report` makes a weekly report from that file.

This page has settings that were tested with version 0.167.0 of the `contrib` distribution. The core distribution lacks the parts that check the sign-in.

## What the server has to do

- **Check each sign-in itself.** Every request carries the token of the person who sends it. herdsman checks the person's domain only on that person's computer, so anybody who gets a token for the same client can send to your address.
- **Name the sender.** The reports name nobody. The Collector adds `verified.email` from the token that it checked, and the weekly report believes only that name.
- **Remove names that a sender wrote.** A request can claim any `verified.email`. The settings delete these names first, and then add them from the token.

## Settings

Save this as `config.yaml`:

```yaml
extensions:
  oidc:
    providers:
      - issuer_url: https://accounts.google.com
        audience: ${env:CLIENT_ID}

receivers:
  otlp:
    protocols:
      http:
        endpoint: 0.0.0.0:4318
        auth:
          authenticator: oidc

processors:
  # Whoever sends a report could write these names into it. They go first, and then
  # come back only from the token that was checked.
  attributes/sender:
    actions:
      - { key: verified.email, action: delete }
      - { key: verified.subject, action: delete }
      - { key: verified.domain, action: delete }
      - { key: verified.email, action: insert, from_context: auth.claims.email }
      - { key: verified.subject, action: insert, from_context: auth.claims.sub }
      - { key: verified.domain, action: insert, from_context: auth.claims.hd }
  # Only people of the organisation. Google sets hd only for its Workspace accounts.
  filter/domain:
    error_mode: propagate
    logs:
      log_record:
        - attributes["verified.domain"] != "${env:DOMAIN}"

exporters:
  file:
    path: /data/usage.json
    # Without this, each start of the Collector empties the file.
    append: true

service:
  extensions: [oidc]
  pipelines:
    logs:
      receivers: [otlp]
      processors: [attributes/sender, filter/domain]
      exporters: [file]
```

| Value | What to put there |
| --- | --- |
| `CLIENT_ID` | The id of herdsman's client at the sign-in provider, the same as in `herdsman auth setup --client-id` |
| `DOMAIN` | The domain of the organisation's Google Workspace |
| `issuer_url` | The provider. For another one than Google, also change `hd` to the claim that names the organisation there |

Do not put a `batch` processor before `attributes/sender`: it drops who sent a report.

## Try it on one computer

This runs the server for yourself alone, on `127.0.0.1`:

```sh
mkdir -p data && chmod 700 data
docker run --rm --name usage-collector --user "$(id -u):$(id -g)" \
  -p 127.0.0.1:4318:4318 \
  -e CLIENT_ID=<client id> -e DOMAIN=<domain> \
  -v "$PWD/config.yaml:/etc/otelcol-contrib/config.yaml:ro" -v "$PWD/data:/data" \
  otel/opentelemetry-collector-contrib:0.167.0
```

In another terminal:

```sh
herdsman auth setup --domain <domain> --client-id <client id> \
  --endpoint http://127.0.0.1:4318 --company-accounts none
herdsman usage doctor
```

Start an agent with herdsman. When `herdsman usage status` says that its report arrived, make the weekly report. `staff.csv` has a column named `email`:

```sh
herdsman usage report --events data/usage.json --staff staff.csv --week <yyyy-Www>
```

## For an organisation

- **HTTPS.** herdsman sends only over HTTPS, or to its own computer. Put a proxy with a certificate in front of the Collector, or set `tls` under `http` in its settings.
- **The client.** With Google, give the client the audience Internal, in a project of the organisation's Workspace. External lets other people sign in too, and then only the domain in these settings keeps them out.
- **The file is about people.** It has their work addresses and the days on which they worked. Let few people read it, and delete old files. To begin a new file, stop the Collector, move the file away and start it again.
- **A wrong domain is not refused.** The Collector accepts such a report and drops it, so the sender's `herdsman usage status` says that it arrived.
- **Several addresses.** Each address gets every report, and the token of the sender with it. Name only servers that you trust.
