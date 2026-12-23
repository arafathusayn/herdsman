-- What each recorded worktree is known by, wherever it is moved to. Its git
-- directory says what it is: a folder below worktrees/ of this repository for a
-- linked worktree, or a clone's own. A record without a row here was written by
-- an earlier herdsman, which did not note this.
CREATE TABLE IF NOT EXISTS identities (
	task       TEXT PRIMARY KEY,
	git_dir    TEXT NOT NULL,
	git_dir_id TEXT NOT NULL,
	made       TEXT NOT NULL
) STRICT;

-- An earlier herdsman runs these too when it writes or removes a record, so that
-- the identity of one tree is never left with the record of another.
CREATE TRIGGER IF NOT EXISTS identity_of_rewritten AFTER UPDATE OF branch, path ON worktrees
BEGIN
	DELETE FROM identities WHERE task = OLD.task;
END;

CREATE TRIGGER IF NOT EXISTS identity_of_removed AFTER DELETE ON worktrees
BEGIN
	DELETE FROM identities WHERE task = OLD.task;
END;
