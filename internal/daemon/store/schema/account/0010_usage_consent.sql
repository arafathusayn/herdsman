-- 0010_usage_consent.sql (account): what a person said yes to (docs/adr/0042).
-- A yes to reports about a personal account is for one sign-in and for the
-- addresses that were shown. The switches of version 9 say neither, so they are
-- off again, and what waits under them goes.
ALTER TABLE usage_person ADD COLUMN sign_in TEXT NOT NULL DEFAULT ''; -- names this sign-in; the next one has another
UPDATE usage_person SET sign_in = lower(hex(randomblob(16))) WHERE signed_out = 0;

DROP TABLE usage_personal;
CREATE TABLE usage_personal (
  org TEXT NOT NULL CHECK (org <> ''),
  service TEXT NOT NULL CHECK (service <> ''),
  sign_in TEXT NOT NULL CHECK (sign_in <> ''),  -- the one that the yes was given in
  series TEXT NOT NULL CHECK (series <> ''),    -- names the totals that begin with it
  PRIMARY KEY (org, service)
) STRICT;
CREATE TABLE usage_personal_address (
  org TEXT NOT NULL,
  service TEXT NOT NULL,
  endpoint TEXT NOT NULL CHECK (endpoint <> ''),
  PRIMARY KEY (org, service, endpoint)
) STRICT;

ALTER TABLE usage_outbox ADD COLUMN service TEXT NOT NULL DEFAULT '';  -- whose use it is about; empty for none
ALTER TABLE usage_outbox ADD COLUMN personal INTEGER NOT NULL DEFAULT 0 CHECK (personal IN (0, 1)); -- goes out only after a yes
UPDATE usage_outbox SET
  service = CASE WHEN json_valid(CAST(body AS TEXT)) THEN CAST(coalesce(json_extract(CAST(body AS TEXT), '$.attributes.service'), '') AS TEXT) ELSE '' END,
  personal = CASE WHEN json_valid(CAST(body AS TEXT)) THEN coalesce(json_extract(CAST(body AS TEXT), '$.name') = 'herdsman.usage.tokens', 0) ELSE 0 END;
DELETE FROM usage_outbox WHERE personal = 1 AND state = 'queued';
-- A reading that was settled is only shown to its person, and version 9 does not say
-- who that was: a refusal can have come after somebody else signed in.
DELETE FROM usage_outbox WHERE state <> 'queued'
  AND CASE WHEN json_valid(CAST(body AS TEXT)) THEN coalesce(json_extract(CAST(body AS TEXT), '$.name') = 'herdsman.usage.limit', 0) ELSE 0 END;
