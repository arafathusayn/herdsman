-- The texts of projects and repositories. The things themselves are nodes. A receipt holds
-- no text, so one that was made again from its receipt has no row here.
CREATE TABLE project_name (project TEXT PRIMARY KEY REFERENCES node(id), name TEXT NOT NULL UNIQUE CHECK (name <> '')) STRICT, WITHOUT ROWID;

-- An address is one repository, however many projects have it.
CREATE TABLE repository_address (repository TEXT PRIMARY KEY REFERENCES node(id), address TEXT NOT NULL UNIQUE CHECK (address <> '')) STRICT, WITHOUT ROWID;
