-- Additive migration from the first Go build. All times are UTC Unix milliseconds.
CREATE TABLE broadcast_allow(
 guild TEXT NOT NULL, channel TEXT NOT NULL, PRIMARY KEY(guild,channel)
) STRICT, WITHOUT ROWID;
CREATE TABLE broadcasts(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 guild TEXT NOT NULL, author TEXT NOT NULL, signature TEXT NOT NULL,
 targets TEXT NOT NULL, body TEXT NOT NULL,
 period_ms INTEGER NOT NULL CHECK(period_ms>=0),
 due_ms INTEGER NOT NULL, created_ms INTEGER NOT NULL, revision INTEGER NOT NULL DEFAULT 1,
 status TEXT NOT NULL CHECK(status IN ('active','paused','ended','deleted'))
) STRICT;
CREATE INDEX broadcasts_due ON broadcasts(status,due_ms);
CREATE INDEX broadcasts_owner ON broadcasts(guild,author,id);
CREATE TABLE broadcast_runs(
 id INTEGER PRIMARY KEY AUTOINCREMENT, job INTEGER NOT NULL REFERENCES broadcasts(id),
 kind TEXT NOT NULL CHECK(kind IN ('manual','scheduled','first')),
 tick_ms INTEGER NOT NULL, started_ms INTEGER NOT NULL, status TEXT NOT NULL,
 revision INTEGER NOT NULL
) STRICT;
CREATE INDEX runs_job ON broadcast_runs(job,id);
CREATE UNIQUE INDEX scheduled_once ON broadcast_runs(job,revision,tick_ms) WHERE kind='scheduled';

CREATE TABLE cases(
 id INTEGER PRIMARY KEY AUTOINCREMENT,
 user_id TEXT NOT NULL, user_name TEXT NOT NULL DEFAULT '',
 actor TEXT NOT NULL, actor_name TEXT NOT NULL DEFAULT '',
 guild TEXT NOT NULL, channel TEXT NOT NULL, message TEXT NOT NULL,
 mode TEXT NOT NULL, reason TEXT NOT NULL, reason_key TEXT NOT NULL,
 scopes TEXT NOT NULL,
 phase TEXT NOT NULL CHECK(phase IN ('preparing','waiting','executing','review','active','failed','canceled','expired','reversing','partial','revoked')),
 effective INTEGER NOT NULL DEFAULT 0 CHECK(effective IN(0,1)),
 serial INTEGER NOT NULL DEFAULT 0,
 created_ms INTEGER NOT NULL, due_ms INTEGER NOT NULL DEFAULT 0, updated_ms INTEGER NOT NULL,
 legacy TEXT, source TEXT NOT NULL DEFAULT 'local', request_id TEXT UNIQUE,
 reversal INTEGER NOT NULL DEFAULT 0, revoker TEXT NOT NULL DEFAULT '0'
) STRICT;
CREATE INDEX cases_user ON cases(user_id,created_ms DESC,id DESC);
CREATE INDEX cases_due ON cases(phase,due_ms);
CREATE TABLE target_locks(
 user_id TEXT PRIMARY KEY, case_id INTEGER NOT NULL UNIQUE REFERENCES cases(id)
) STRICT, WITHOUT ROWID;
CREATE TABLE case_results(
 case_id INTEGER NOT NULL REFERENCES cases(id), op TEXT NOT NULL, guild TEXT NOT NULL, summary TEXT NOT NULL,
 PRIMARY KEY(case_id,op,guild)
) STRICT, WITHOUT ROWID;
CREATE TABLE role_actions(
 id INTEGER PRIMARY KEY AUTOINCREMENT, case_id INTEGER NOT NULL REFERENCES cases(id),
 op TEXT NOT NULL CHECK(op IN('remove','restore')),
 guild TEXT NOT NULL, role_id TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN('planned','intent','done','failed','unknown','interrupted','held','exempt')),
 detail TEXT NOT NULL DEFAULT '', changed_ms INTEGER NOT NULL,
 attempt INTEGER NOT NULL DEFAULT 0,
 UNIQUE(case_id,op,guild,role_id)
) STRICT;
CREATE INDEX role_review ON role_actions(state,case_id);
CREATE TABLE case_audit(
 id INTEGER PRIMARY KEY, case_id INTEGER NOT NULL REFERENCES cases(id),
 actor TEXT NOT NULL, action TEXT NOT NULL, action_id INTEGER,
 before_state TEXT NOT NULL, after_state TEXT NOT NULL, reason TEXT NOT NULL, at_ms INTEGER NOT NULL
) STRICT;
CREATE TABLE evidence(
 case_id INTEGER NOT NULL REFERENCES cases(id), channel TEXT NOT NULL,
 card TEXT NOT NULL DEFAULT '0', snapshot TEXT NOT NULL DEFAULT '0', PRIMARY KEY(case_id,channel)
) STRICT, WITHOUT ROWID;
CREATE TABLE votes(
 case_id INTEGER PRIMARY KEY REFERENCES cases(id), guild TEXT NOT NULL, channel TEXT NOT NULL,
 message TEXT NOT NULL, panel_id TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN('pending','vetoed','deleting','deleted','failed','unknown'))
) STRICT;
CREATE TABLE ballots(
 case_id INTEGER NOT NULL REFERENCES votes(case_id), user_id TEXT NOT NULL,
 approve INTEGER NOT NULL CHECK(approve IN(0,1)), PRIMARY KEY(case_id,user_id)
) STRICT, WITHOUT ROWID;

-- The primary key is also the delivery idempotency key. An unknown outcome
-- survives a restart and is deliberately not eligible for automatic redelivery.
CREATE TABLE deliveries(
 scope TEXT NOT NULL, kind TEXT NOT NULL, target TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN('intent','done','failed','unknown')),
 remote_id TEXT NOT NULL DEFAULT '0', updated_ms INTEGER NOT NULL,
 PRIMARY KEY(scope,kind,target)
) STRICT, WITHOUT ROWID;
CREATE INDEX deliveries_state ON deliveries(state);
PRAGMA user_version=2;
