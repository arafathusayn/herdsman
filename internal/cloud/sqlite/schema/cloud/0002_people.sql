-- Who the people are, and their sign-ins. Whether somebody was removed stands in blocked,
-- and nowhere else. A NULL time is one that never was.
CREATE TABLE person (
  id TEXT PRIMARY KEY REFERENCES node(id),
  issuer TEXT NOT NULL, subject TEXT NOT NULL,
  email TEXT NOT NULL, email_from INTEGER,  -- the only place with an email
  added_at INTEGER NOT NULL,
  ended_at INTEGER, undated INTEGER NOT NULL CHECK (undated IN (0, 1)),
  generation INTEGER NOT NULL CHECK (generation >= 0),
  UNIQUE (issuer, subject)
) STRICT, WITHOUT ROWID;

CREATE TABLE first_admin (
  one INTEGER PRIMARY KEY CHECK (one = 1),
  person TEXT NOT NULL UNIQUE REFERENCES person(id) DEFERRABLE INITIALLY DEFERRED
) STRICT;

-- One sign-in on one computer.
CREATE TABLE family (
  id TEXT PRIMARY KEY, person TEXT NOT NULL REFERENCES person(id),
  computer TEXT NOT NULL, client TEXT NOT NULL, nonce TEXT NOT NULL,
  issued_at INTEGER NOT NULL, mark_at INTEGER NOT NULL, saved_at INTEGER NOT NULL,
  epoch TEXT NOT NULL,
  UNIQUE (id, person)
) STRICT, WITHOUT ROWID;
CREATE INDEX family_person ON family(person);
CREATE INDEX family_mark ON family(mark_at);

-- The SHA-256 of a token. The token itself is never here.
CREATE TABLE credential (
  digest BLOB PRIMARY KEY CHECK (length(digest) = 32),
  family TEXT NOT NULL, person TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('access', 'renewal')),
  expires_at INTEGER NOT NULL, used INTEGER NOT NULL CHECK (used IN (0, 1)),
  FOREIGN KEY (family, person) REFERENCES family(id, person) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
CREATE INDEX credential_family ON credential(family, person);
CREATE INDEX credential_person ON credential(person);
CREATE INDEX credential_expires ON credential(expires_at);

-- The SHA-256 of a challenge that was used, until no proof for it can count any more.
CREATE TABLE challenge (
  digest BLOB PRIMARY KEY CHECK (length(digest) = 32), until_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
CREATE INDEX challenge_until ON challenge(until_at);

-- Open asks which actions the receipts have. The first open of an older file has to do
-- without this.
CREATE INDEX receipt_action ON receipt(json_extract(CAST(body AS TEXT), '$.action'));
