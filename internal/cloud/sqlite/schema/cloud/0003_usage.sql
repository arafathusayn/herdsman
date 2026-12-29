-- What was used, as the computers said it. An AI service's kinds of tokens are columns: the
-- first five are the largest whole snapshot, and the top_ ones the highest numbers of the
-- snapshots with the same total. NULL is a number that nobody gave.

-- A fact about a person. It names no project.
CREATE TABLE usage_report (
  number INTEGER PRIMARY KEY,
  person TEXT NOT NULL, id TEXT NOT NULL,
  fact TEXT NOT NULL CHECK (fact IN ('active', 'limit', 'tokens')),
  set_aside INTEGER NOT NULL CHECK (set_aside IN (0, 1)),
  service TEXT, account TEXT,
  -- of a limit
  name TEXT, window_ns INTEGER, used REAL, resets_at INTEGER, applies INTEGER CHECK (applies IN (0, 1)),
  -- of tokens
  complete INTEGER CHECK (complete IN (0, 1)),
  total INTEGER, input INTEGER, output INTEGER, cache_read INTEGER, cache_write INTEGER,
  top_total INTEGER, top_input INTEGER, top_output INTEGER, top_cache_read INTEGER, top_cache_write INTEGER,
  CHECK (fact = 'active' OR service IS NOT NULL AND account IS NOT NULL),
  CHECK (fact <> 'limit' OR name IS NOT NULL AND window_ns IS NOT NULL AND applies IS NOT NULL),
  CHECK (fact <> 'tokens' OR complete IS NOT NULL),
  UNIQUE (person, id)
) STRICT;

-- When a report was read, by the computer's own calendar: the latest time of each day.
CREATE TABLE usage_seen (
  report INTEGER NOT NULL REFERENCES usage_report(number) ON DELETE CASCADE,
  person TEXT NOT NULL,
  at INTEGER NOT NULL,
  PRIMARY KEY (report, at)
) STRICT, WITHOUT ROWID;
CREATE INDEX usage_seen_person ON usage_seen(person, at);
CREATE INDEX usage_seen_at ON usage_seen(at);

-- One series of work in a project, with the numbers of the membership and of the link that
-- it was accepted with. Those are looked up in the same transaction, and never again.
CREATE TABLE usage_entry (
  number INTEGER PRIMARY KEY,
  person TEXT NOT NULL, installation TEXT NOT NULL, session TEXT NOT NULL, run TEXT NOT NULL,
  service TEXT NOT NULL, model TEXT NOT NULL, day INTEGER NOT NULL,
  project TEXT NOT NULL, membership INTEGER NOT NULL, repository TEXT NOT NULL, link INTEGER NOT NULL,
  account TEXT NOT NULL,
  clock TEXT NOT NULL, server_at INTEGER NOT NULL, took_ms INTEGER NOT NULL,
  first_at INTEGER NOT NULL, last_at INTEGER NOT NULL,
  set_aside INTEGER NOT NULL CHECK (set_aside IN (0, 1)), complete INTEGER NOT NULL CHECK (complete IN (0, 1)),
  total INTEGER, input INTEGER, output INTEGER, cache_read INTEGER, cache_write INTEGER,
  top_total INTEGER, top_input INTEGER, top_output INTEGER, top_cache_read INTEGER, top_cache_write INTEGER
) STRICT;
-- What names a series. Its first three also find the work of one person in one project.
CREATE UNIQUE INDEX usage_entry_series ON usage_entry(person, project, day, installation, session, run, service, model, membership, repository, link);
CREATE INDEX usage_entry_person ON usage_entry(person, day);
CREATE INDEX usage_entry_project ON usage_entry(project, day);
CREATE INDEX usage_entry_day ON usage_entry(day);

-- The sum of the sizes of a person's reports and entries, as the rules count them. It is
-- asked at every request, so it is kept.
CREATE TABLE usage_room (person TEXT PRIMARY KEY, bytes INTEGER NOT NULL) STRICT, WITHOUT ROWID;

-- The runs of the Cloud's own clock. The one that goes on has no end.
CREATE TABLE clock_run (
  name TEXT PRIMARY KEY, boot TEXT NOT NULL, wall_at INTEGER NOT NULL, elapsed_ms INTEGER NOT NULL,
  end_at INTEGER
) STRICT, WITHOUT ROWID;
CREATE UNIQUE INDEX clock_run_one ON clock_run((1)) WHERE end_at IS NULL;
CREATE INDEX clock_run_end ON clock_run(end_at);
