-- 0008_usage.sql (account): who is signed in for usage reporting, whose
-- personal accounts are switched on, and the events that wait to be sent
-- (docs/adr/0038). Every table starts empty. No token and no secret goes here.
CREATE TABLE usage_person (
  one INTEGER PRIMARY KEY CHECK (one = 1),      -- at most one row
  issuer TEXT NOT NULL CHECK (issuer <> ''),
  subject TEXT NOT NULL CHECK (subject <> ''),  -- with issuer, who it is
  email TEXT NOT NULL,                          -- for display only
  signed_in INTEGER NOT NULL
) STRICT;

-- the services whose owner switched the tracking of a personal account on
CREATE TABLE usage_personal (
  service TEXT PRIMARY KEY CHECK (service <> '')
) STRICT;

CREATE TABLE usage_outbox (
  seq INTEGER PRIMARY KEY,         -- the order in which events go out
  event_id TEXT NOT NULL UNIQUE CHECK (event_id <> ''),
  body BLOB NOT NULL,
  state TEXT NOT NULL CHECK (state IN ('queued','sent','refused'))
) STRICT;
CREATE INDEX usage_outbox_state ON usage_outbox(state, seq);
