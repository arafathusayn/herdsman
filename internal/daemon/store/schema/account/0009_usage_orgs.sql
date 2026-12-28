-- 0009_usage_orgs.sql (account): usage reporting for more than one organisation
-- (docs/adr/0041). Nobody could sign in with the tables of version 8, so they are
-- empty and are made again: a person and the switches for each organisation, and
-- a queue for each of its addresses. No token and no secret goes here.
DROP TABLE usage_outbox;
DROP TABLE usage_personal;
DROP TABLE usage_person;

CREATE TABLE usage_person (
  org TEXT PRIMARY KEY CHECK (org <> ''),       -- its name in the settings
  issuer TEXT NOT NULL CHECK (issuer <> ''),
  subject TEXT NOT NULL CHECK (subject <> ''),  -- with issuer, who it is
  email TEXT NOT NULL,                          -- for display only
  client TEXT NOT NULL,                         -- the provider's client that it is of
  ended INTEGER NOT NULL CHECK (ended IN (0, 1)), -- of no use until the next sign-in
  signed_in INTEGER NOT NULL
) STRICT;

-- the services whose owner switched the tracking of a personal account on
CREATE TABLE usage_personal (
  org TEXT NOT NULL CHECK (org <> ''),
  service TEXT NOT NULL CHECK (service <> ''),
  PRIMARY KEY (org, service)
) STRICT;

CREATE TABLE usage_outbox (
  seq INTEGER PRIMARY KEY,         -- the order in which events go out
  org TEXT NOT NULL CHECK (org <> ''),
  endpoint TEXT NOT NULL CHECK (endpoint <> ''),
  event_id TEXT NOT NULL CHECK (event_id <> ''),
  about TEXT NOT NULL DEFAULT '',  -- names its accounts without their ids; it is not sent
  body BLOB NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('queued','sent','refused')),
  UNIQUE (org, endpoint, event_id)
) STRICT;
CREATE INDEX usage_outbox_state ON usage_outbox(org, endpoint, state, seq);
