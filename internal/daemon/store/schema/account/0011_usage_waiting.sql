-- 0011_usage_waiting.sql (account): since when each usage event waits. An event says
-- which day or hour it is about, and not when it came. For one that waits already
-- the time counts from this migration.
ALTER TABLE usage_outbox ADD COLUMN queued_at INTEGER NOT NULL DEFAULT 0; -- seconds since 1970; kept while the event waits
UPDATE usage_outbox SET queued_at = unixepoch() WHERE state = 'queued';
