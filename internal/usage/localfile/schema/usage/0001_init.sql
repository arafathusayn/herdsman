-- 0001_init.sql (usage): the sessions that are counted now, and the reports of them that
-- the outbox did not get yet. No secret is in it, and no id of an account, a
-- conversation or a tool's session: only digests.
CREATE TABLE meta (k TEXT PRIMARY KEY, v TEXT NOT NULL) STRICT;   -- kind=usage, created_by, …
CREATE TABLE live_member (        -- one session for one organisation
  id INTEGER PRIMARY KEY, org TEXT NOT NULL, session BLOB NOT NULL,  -- the digest of its secret
  state TEXT NOT NULL,             -- usage.State in JSON, without what is in live_seen
  UNIQUE (org, session)
) STRICT;
CREATE TABLE live_seen (          -- what was counted; it can be thousands of rows, and few change
  member INTEGER NOT NULL REFERENCES live_member(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('counter','interval')), name TEXT NOT NULL,
  started INTEGER NOT NULL, ended INTEGER NOT NULL,  -- nanoseconds; an interval has no start here
  total INTEGER NOT NULL,
  PRIMARY KEY (member, kind, name)
) STRICT, WITHOUT ROWID;
CREATE TABLE pending_event (      -- it outlives its session
  seq INTEGER PRIMARY KEY,         -- a row that is written again gets the next one
  org TEXT NOT NULL, endpoint TEXT NOT NULL, event_id TEXT NOT NULL,
  service TEXT NOT NULL, issuer TEXT NOT NULL, subject TEXT NOT NULL, sign_in TEXT NOT NULL, series TEXT NOT NULL,
  event TEXT NOT NULL,             -- usage.Event in JSON
  session BLOB NOT NULL, conversation TEXT NOT NULL, named INTEGER NOT NULL,  -- usage.Origin; nanoseconds
  replaced INTEGER NOT NULL CHECK (replaced IN (0, 1)),
  UNIQUE (org, endpoint, event_id, session, conversation)  -- a newer one takes its place
) STRICT;
CREATE TABLE lost (               -- counts can be missing
  org TEXT PRIMARY KEY, since INTEGER NOT NULL  -- unix seconds of the first time
) STRICT;
