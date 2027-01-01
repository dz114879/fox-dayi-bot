-- A revision covers the entire mapping graph, not just the edited item.
CREATE TABLE notice_settings (
 id INTEGER PRIMARY KEY CHECK(id=1), revision INTEGER NOT NULL CHECK(revision>0),
 document TEXT NOT NULL CHECK(json_valid(document))
) STRICT;
ALTER TABLE cases ADD COLUMN notice TEXT CHECK(notice IS NULL OR json_valid(notice));
PRAGMA user_version=6;
