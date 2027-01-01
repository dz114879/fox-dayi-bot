package moderation

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/templates"
)

func TestReadyDocumentAndCaseRequirements(t *testing.T) {
	ctx := t.Context()
	if !errors.Is(Ready(ctx, nil), templates.ErrMissing) {
		t.Fatal("accepted nil database")
	}
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "ready.sqlite"))
	must(t, err)
	defer db.Close()
	if !errors.Is(Ready(ctx, db), templates.ErrMissing) {
		t.Fatal("accepted missing notice document")
	}
	must(t, sim.SeedNotices(ctx, db))
	if err := Ready(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE notice_settings SET document='{}'`); err != nil {
		t.Fatal(err)
	}
	if err := Ready(ctx, db); err == nil {
		t.Fatal("accepted invalid notice document")
	}
}

func TestReadyBlocksPendingWorkWithoutNotice(t *testing.T) {
	addCase := func(f *fixture, phase string) int64 {
		f.t.Helper()
		res, err := f.DB.Exec(`INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,updated_ms)
 VALUES('44','2','1','74','555','normal','旧原因','third','[]',?,1,1)`, phase)
		must(f.t, err)
		id, err := res.LastInsertId()
		must(f.t, err)
		return id
	}
	addAction := func(f *fixture, id int64, op, state string) {
		f.t.Helper()
		_, err := f.DB.Exec(`INSERT INTO role_actions(case_id,op,guild,role_id,state,changed_ms) VALUES(?,?,'1','11',?,1)`, id, op, state)
		must(f.t, err)
	}
	addDelivery := func(f *fixture, id int64, kind string) {
		f.t.Helper()
		_, err := f.DB.Exec(`INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES(?,?,'71','queued',1)`, fmt.Sprintf("case/%d", id), kind)
		must(f.t, err)
	}
	for _, tc := range []struct {
		name    string
		phase   string
		prepare func(*fixture, int64)
		blocked bool
	}{
		{"waiting appointment", "waiting", nil, true},
		{"blank appeal", "waiting", func(f *fixture, id int64) {
			f.sql(`UPDATE cases SET notice='{"Body":"文","Verify":"验","Appeal":"  "}'`)
		}, true},
		{"preparing", "preparing", nil, true},
		{"executing removal", "executing", nil, true},
		{"review without known operation", "review", nil, true},
		{"review pending removal", "review", func(f *fixture, id int64) {
			addAction(f, id, "remove", "unknown")
		}, true},
		{"active queued public notice", "active", func(f *fixture, id int64) {
			addDelivery(f, id, "public")
		}, true},
		{"active queued dm part", "active", func(f *fixture, id int64) {
			addDelivery(f, id, "dm_0002")
		}, true},
		{"malformed pending dm", "active", func(f *fixture, id int64) {
			addDelivery(f, id, "dm_x")
		}, true},
		{"restore does not exempt pending removal", "review", func(f *fixture, id int64) {
			addAction(f, id, "remove", "unknown")
			addAction(f, id, "restore", "unknown")
		}, true},
		{"review restore only", "review", func(f *fixture, id int64) {
			addAction(f, id, "remove", "done")
			addAction(f, id, "restore", "unknown")
			addDelivery(f, id, "reverse_1_review")
		}, false},
		{"legacy active without queued notice", "active", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			id := addCase(f, tc.phase)
			if tc.prepare != nil {
				tc.prepare(f, id)
			}
			err := Ready(f.ctx, f.DB)
			if tc.blocked {
				if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("#%d (%s)", id, tc.phase)) {
					t.Fatalf("accepted missing notice: %v", err)
				}
				if _, err := New(f.DB, f.cfg, f.d); err == nil {
					t.Fatal("New accepted missing notice")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err := New(f.DB, f.cfg, f.d); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRestartResolvesLegacyRestoreReviewWithoutNotice(t *testing.T) {
	f := setup(t)
	f.sql(`INSERT INTO cases(user_id,user_name,actor,actor_name,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,serial,created_ms,due_ms,updated_ms,source)
 VALUES('44','测试目标','2','测试员','1','74','555','normal','旧原因','third','[]','active',1,1,1000,0,1000,'local')`)
	f.sql(`INSERT INTO case_results(case_id,op,guild,summary) VALUES(1,'remove','1','已完成')`)
	f.sql(`INSERT INTO role_actions(case_id,op,guild,role_id,state,detail,changed_ms) VALUES(1,'remove','1','11','done','已完成',1000)`)
	f.d.Members[sim.Pair{Guild: 1, User: 44}] = community.Member{Present: true, Roles: []ID{80}}
	f.d.OnChange = func(c community.Change) community.Outcome {
		if c.Restore {
			return community.Unknown
		}
		return community.Done
	}
	report, err := f.RevokeIfLatest(f.ctx, owner, 44, 0, nil)
	must(t, err)
	check(t, report.Phase == "review" && len(report.Actions) == 2 &&
		report.Actions[1].Op == "restore" && report.Actions[1].State == "unknown", report)
	check(t, f.count("SELECT count(*) FROM cases WHERE id=1 AND notice IS NULL") == 1, "legacy notice changed")
	check(t, len(f.d.Changes) == 1 && f.d.Changes[0].Restore, f.d.Changes)

	f.restart()
	check(t, len(f.d.Changes) == 1, "restart replayed role writes", f.d.Changes)
	pending, err := f.Pending(f.ctx, owner)
	must(t, err)
	check(t, len(pending) == 1 && pending[0].Op == "restore" && pending[0].State == "unknown", pending)
	before := len(f.d.Changes)
	resolved, err := f.Resolve(f.ctx, owner, pending[0], true, "审计恢复")
	must(t, err)
	check(t, resolved.Phase == "revoked" && !resolved.Effective && resolved.Count == 0, resolved)
	check(t, len(f.d.Changes) == before, "resolution replayed role writes", f.d.Changes)
	check(t, f.count("SELECT count(*) FROM target_locks") == 0, "target still locked")
	check(t, len(f.sent("dm")) == 0 && len(f.sent("public")) == 0, "sent success notices")
	f.restart()
	check(t, len(f.d.Changes) == before, "second restart replayed role writes", f.d.Changes)
}
