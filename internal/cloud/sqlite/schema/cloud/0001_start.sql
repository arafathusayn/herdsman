-- What every domain shares. A domain's own tables come in a file of their own.
-- Times are milliseconds since 1970. Every column has an entry in register.go.
CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) STRICT;

CREATE TABLE installation (
  one INTEGER PRIMARY KEY CHECK (one = 1),
  id TEXT NOT NULL,
  -- What names another epoch was not issued by this installation as it is now.
  epoch TEXT NOT NULL, epoch_at INTEGER NOT NULL,
  -- archive: receipts go to an archive outside; definitions: there is none, and a lost
  -- installation is set up again by hand.
  recovery TEXT NOT NULL CHECK (recovery IN ('archive', 'definitions')),
  ceiling INTEGER NOT NULL  -- how large this file may ever get, in bytes
) STRICT;

CREATE TABLE node (id TEXT PRIMARY KEY, kind TEXT NOT NULL, added_at INTEGER NOT NULL) STRICT, WITHOUT ROWID;

CREATE TABLE link (
  id TEXT PRIMARY KEY, kind TEXT NOT NULL,
  src TEXT NOT NULL REFERENCES node(id), dst TEXT NOT NULL REFERENCES node(id),
  from_at INTEGER NOT NULL, to_at INTEGER,  -- holds in [from_at, to_at)
  generation INTEGER NOT NULL CHECK (generation >= 1),
  CHECK (to_at IS NULL OR to_at >= from_at),
  UNIQUE (kind, src, dst, generation)
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX link_live ON link(kind, src, dst) WHERE to_at IS NULL;
CREATE INDEX link_src ON link(src, kind);
CREATE INDEX link_dst ON link(dst, kind);
CREATE TRIGGER link_is_never_deleted BEFORE DELETE ON link
  BEGIN SELECT RAISE(ABORT, 'a link is ended, never deleted'); END;
CREATE TRIGGER link_only_ends BEFORE UPDATE ON link
  WHEN OLD.to_at IS NOT NULL OR NEW.to_at IS NULL OR NEW.id <> OLD.id OR NEW.kind <> OLD.kind
    OR NEW.src <> OLD.src OR NEW.dst <> OLD.dst OR NEW.from_at <> OLD.from_at OR NEW.generation <> OLD.generation
  BEGIN SELECT RAISE(ABORT, 'a link can only be ended, once'); END;

CREATE TABLE audit (
  number INTEGER PRIMARY KEY AUTOINCREMENT,
  actor TEXT NOT NULL, action TEXT NOT NULL, object TEXT NOT NULL, rule TEXT NOT NULL, at INTEGER NOT NULL
) STRICT;

CREATE TABLE receipt (
  number INTEGER PRIMARY KEY CHECK (number >= 1),
  body BLOB NOT NULL,  -- the whole receipt as JSON, ids only
  safe INTEGER NOT NULL DEFAULT 0 CHECK (safe IN (0, 1))
) STRICT;
CREATE INDEX receipt_waiting ON receipt(number) WHERE safe = 0;

CREATE TABLE operation (
  person TEXT NOT NULL, computer TEXT NOT NULL, id TEXT NOT NULL,
  digest BLOB NOT NULL, results TEXT NOT NULL,  -- a JSON list of ids
  PRIMARY KEY (person, computer, id)
) STRICT, WITHOUT ROWID;

CREATE TABLE blocked (
  issuer TEXT NOT NULL, subject TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (issuer, subject)
) STRICT, WITHOUT ROWID;

CREATE TABLE mark (
  tool TEXT NOT NULL, id TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (tool, id)
) STRICT, WITHOUT ROWID;
