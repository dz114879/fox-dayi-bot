-- Only queued rows are eligible for first delivery. An intent may have
-- reached Discord even when the caller never saw a response.
CREATE TABLE delivery_v3(
 scope TEXT NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN('queued','intent','done','failed','unknown','skipped')),
 remote_id TEXT NOT NULL DEFAULT '0', updated_ms INTEGER NOT NULL,
 detail TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(scope,kind,target)
) STRICT, WITHOUT ROWID;
INSERT INTO delivery_v3(scope,kind,target,state,remote_id,updated_ms)
 SELECT scope,kind,target,state,remote_id,updated_ms FROM deliveries;
DROP TABLE deliveries;
ALTER TABLE delivery_v3 RENAME TO deliveries;
CREATE INDEX deliveries_state ON deliveries(state,scope);
CREATE INDEX deliveries_links ON deliveries(kind,state,scope) WHERE kind IN('card','snapshot','vote','delete_original');

-- Keep counts only. No interaction payloads or author IDs are stored here.
CREATE TABLE daily_operations(
 day TEXT NOT NULL, kind TEXT NOT NULL, amount INTEGER NOT NULL CHECK(amount >= 0),
 PRIMARY KEY(day,kind)
) STRICT, WITHOUT ROWID;
PRAGMA user_version=3;
