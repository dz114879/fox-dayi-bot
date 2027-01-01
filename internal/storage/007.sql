-- Keep the attachment bytes only until the last queued target is claimed.
CREATE TABLE notice_audit (
 revision INTEGER PRIMARY KEY, actor TEXT NOT NULL, guild TEXT NOT NULL,
 at_ms INTEGER NOT NULL, action TEXT NOT NULL, object TEXT NOT NULL,
 summary TEXT NOT NULL, management_guild TEXT NOT NULL,
 payload TEXT CHECK(payload IS NULL OR json_valid(payload))
) STRICT;
PRAGMA user_version=7;
