-- A token can also be one for an AI tool: a code, or the pair that comes out of it. SQLite
-- cannot change a CHECK, so the table is made anew. Nothing refers to it.
CREATE TABLE credential_new (
  digest BLOB PRIMARY KEY CHECK (length(digest) = 32),
  family TEXT NOT NULL, person TEXT NOT NULL,
  kind TEXT NOT NULL CHECK (kind IN ('access', 'renewal', 'browser', 'mcp_code', 'mcp_access', 'mcp_renewal')),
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

-- What the tokens of a tool are good for. Every sign-in that is here already is of a computer
-- or a browser.
ALTER TABLE family ADD COLUMN resource TEXT NOT NULL DEFAULT '';
CREATE INDEX family_tool ON family(client) WHERE resource <> '';

-- The AI tools that an admin registered. One that came back from a receipt has no name and
-- no address.
CREATE TABLE mcp_client (
  id TEXT PRIMARY KEY, name TEXT UNIQUE, added_at INTEGER NOT NULL
) STRICT, WITHOUT ROWID;
CREATE TABLE mcp_redirect (
  client TEXT NOT NULL REFERENCES mcp_client(id) ON DELETE CASCADE, address TEXT NOT NULL,
  PRIMARY KEY (client, address)
) STRICT, WITHOUT ROWID;
