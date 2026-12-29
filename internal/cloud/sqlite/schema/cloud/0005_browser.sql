-- A token can also be the session of a browser. SQLite cannot change a CHECK, so the table is
-- made anew. Nothing refers to it.
CREATE TABLE credential_new (
  digest BLOB PRIMARY KEY CHECK (length(digest) = 32),
  family TEXT NOT NULL, person TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('access', 'renewal', 'browser')),
  expires_at INTEGER NOT NULL, used INTEGER NOT NULL CHECK (used IN (0, 1)),
  FOREIGN KEY (family, person) REFERENCES family(id, person) ON DELETE CASCADE
) STRICT, WITHOUT ROWID;
INSERT INTO credential_new(digest, family, person, kind, expires_at, used)
  SELECT digest, family, person, kind, expires_at, used FROM credential;
DROP TABLE credential;
ALTER TABLE credential_new RENAME TO credential;
CREATE INDEX credential_family ON credential(family, person);
CREATE INDEX credential_person ON credential(person);
CREATE INDEX credential_expires ON credential(expires_at);
