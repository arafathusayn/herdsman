-- 0001_init.sql (usage): what a daemon that stopped cleanly leaves to the next one, written
-- once. No secret is in it, and no id of an account, a conversation or a tool's session:
-- only digests. Other fields in a JSON value need another version of this file, or one that is
-- missing would be read as nothing.
CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) STRICT;   -- kind=usage, run=the daemon that wrote it, digest=of every other value
CREATE TABLE org (
  org TEXT PRIMARY KEY,
  sign_in TEXT NOT NULL,           -- the one that all of it is of; empty for nobody
  lost INTEGER                     -- since when counts can be missing, in unix seconds
) STRICT;
CREATE TABLE session (             -- one session for one organisation
  org TEXT NOT NULL REFERENCES org(org), session BLOB NOT NULL CHECK (length(session) = 32),  -- the digest of its secret
  state TEXT NOT NULL,             -- usage.State in JSON
  PRIMARY KEY (org, session)
) STRICT, WITHOUT ROWID;
CREATE TABLE report (              -- the outbox does not have it yet
  seq INTEGER PRIMARY KEY,
  org TEXT NOT NULL REFERENCES org(org), endpoint TEXT NOT NULL,
  service TEXT NOT NULL, issuer TEXT NOT NULL, subject TEXT NOT NULL, sign_in TEXT NOT NULL, series TEXT NOT NULL,
  event TEXT NOT NULL,             -- usage.Event in JSON
  session BLOB NOT NULL CHECK (length(session) = 32), conversation TEXT NOT NULL, named INTEGER NOT NULL,  -- usage.Origin; nanoseconds
  replaced INTEGER NOT NULL CHECK (replaced IN (0, 1))
) STRICT;
CREATE TABLE link (                -- one session of a tool
  tool BLOB PRIMARY KEY CHECK (length(tool) = 32),  -- the digest of the secret that the tool has
  execution TEXT NOT NULL, service TEXT NOT NULL, address TEXT NOT NULL,
  over INTEGER NOT NULL CHECK (over IN (0, 1))      -- nothing of it counts any more, and its members only finish their days
) STRICT, WITHOUT ROWID;
CREATE TABLE member (              -- whose sessions it is
  tool BLOB NOT NULL REFERENCES link(tool), org TEXT NOT NULL, session BLOB NOT NULL CHECK (length(session) = 32),
  PRIMARY KEY (tool, org), FOREIGN KEY (org, session) REFERENCES session(org, session)
) STRICT, WITHOUT ROWID;
