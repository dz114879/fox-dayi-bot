-- Shared with the future offline importer. Only create in an empty database.
PRAGMA application_id = 0x464F5832;
PRAGMA user_version = 1;

CREATE TABLE hosts (
    host TEXT PRIMARY KEY,
    verdict TEXT NOT NULL CHECK(verdict IN ('good','bad')),
    name TEXT NOT NULL,
    note TEXT NOT NULL,
    revision TEXT NOT NULL
) STRICT, WITHOUT ROWID;

CREATE TABLE host_audit (
    id INTEGER PRIMARY KEY,
    at_utc TEXT NOT NULL,
    actor TEXT NOT NULL,
    guild TEXT NOT NULL,
    action TEXT NOT NULL CHECK(action IN ('add','edit','remove')),
    host TEXT NOT NULL,
    before_json TEXT,
    after_json TEXT
) STRICT;
