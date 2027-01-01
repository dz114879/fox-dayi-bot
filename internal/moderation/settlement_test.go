package moderation

import (
	"errors"
	"testing"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

func TestFirstConfirmedRemovalContinuesLegacySerial(t *testing.T) {
	f := setup(t)
	f.sql(`INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,serial,created_ms,updated_ms,source) VALUES
 ('44','2','1','0','0','legacy','','','[]','active',1,4,1,1,'legacy'),
 ('44','2','1','0','0','legacy','','','[]','failed',0,9,2,2,'legacy')`)
	f.d.OnChange = func(a community.Change) community.Outcome {
		if a.Guild == 6 {
			r, err := f.Detail(f.ctx, owner, a.CaseID)
			must(t, err)
			check(t, r.Phase == "executing" && r.Effective && r.Serial == 5 && r.Count == 2, r)
			page, err := f.History(f.ctx, owner, 44, 0, 10)
			must(t, err)
			history := page.Cases
			check(t, page.Effective == 2 && len(history) == 3 && history[0].Serial == 5 && history[1].Serial == 9 && history[2].Serial == 4, history)
			check(t, len(r.Deliveries) == 0 && len(f.d.Sent) == 0, "premature notifications")
			return community.Unknown
		}
		return community.Done
	}
	r := f.start(req("linked", 44))
	check(t, r.Phase == "review" && r.Count == 2 && r.Serial == 5 && len(f.sent("dm")) == 0, r)
	f.restart()
	r, err := f.Resolve(f.ctx, owner, r.Actions[1], true, "已确认第二服移除")
	must(t, err)
	check(t, r.Phase == "active" && r.Count == 2 && r.Serial == 5 && len(f.sent("dm")) == 1 && len(f.d.Changes) == 2, r)
}

func TestRemovalAndSerialCommitTogether(t *testing.T) {
	f := setup(t)
	f.sql(`CREATE TEMP TRIGGER stop BEFORE UPDATE OF effective ON cases WHEN NEW.effective=1 BEGIN SELECT RAISE(FAIL,'test'); END`)
	r, err := f.Start(f.ctx, req("lost", 44))
	check(t, err != nil && r.Phase == "review" && r.Count == 0 && r.Serial == 0 && !r.Effective, r, err)
	check(t, r.Actions[0].State == "unknown" && r.Actions[1].State == "interrupted" && len(f.d.Changes) == 1, r.Actions)
	_, err = f.Resolve(f.ctx, owner, r.Actions[0], true, "审计确认已移除")
	check(t, err != nil && f.count("SELECT count(*) FROM case_audit") == 0, err)
	f.restart()
	r, err = f.Resolve(f.ctx, owner, r.Actions[0], true, "审计确认已移除")
	must(t, err)
	check(t, r.Phase == "active" && r.Count == 1 && r.Serial == 1 && len(f.d.Changes) == 1, r)
}

func TestResolveRejectsPreviousRestoreAttempt(t *testing.T) {
	f := setup(t)
	delete(f.cfg.Guilds, 6)
	f.start(req("original", 44))
	f.d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
	restore := func() Action {
		r, err := f.Revoke(f.ctx, owner, 44, nil)
		must(t, err)
		pending, err := f.Pending(f.ctx, owner)
		must(t, err)
		check(t, r.Phase == "review" && len(pending) == 1, r, pending)
		return pending[0]
	}
	first := restore()
	r, err := f.Resolve(f.ctx, owner, first, false, "第一次未生效")
	must(t, err)
	check(t, r.Phase == "partial", r)
	second := restore()
	check(t, second.ID == first.ID && second.Attempt == first.Attempt+1, first, second)
	_, err = f.Resolve(f.ctx, owner, first, true, "第一次的过时确认")
	check(t, errors.Is(err, storage.ErrChanged), err)
	f.restart()
	r, err = f.Detail(f.ctx, owner, first.CaseID)
	must(t, err)
	check(t, r.Phase == "review" && r.Count == 1 && f.count("SELECT count(*) FROM target_locks") == 1, r)
	check(t, f.count("SELECT count(*) FROM case_audit WHERE action='resolve'") == 1, "stale confirmation audited")
	r, err = f.Resolve(f.ctx, owner, second, true, "第二次已生效")
	must(t, err)
	check(t, r.Phase == "revoked" && r.Count == 0 && len(f.d.Changes) == 3, r)
}
func TestWeightedReviewAndPartialReversal(t *testing.T) {
	f := setup(t)
	r := req("double", 44)
	r.Weight = 2
	f.d.OnChange = func(a community.Change) community.Outcome {
		if a.Guild == 6 {
			return community.Unknown
		}
		return community.Done
	}
	pending := f.start(r)
	check(t, pending.Count == 2 && pending.Effective && pending.Phase == "review" && len(f.sent("dm")) == 0 && len(f.sent("public")) == 0, pending)
	f.restart()
	// The remote removal succeeded but its acknowledgment was lost.
	f.d.Members[sim.Pair{Guild: 6, User: 44}] = community.Member{Present: true, Roles: []ID{80}}
	v, err := f.Resolve(f.ctx, owner, pending.Actions[1], true, "合成核实依据")
	must(t, err)
	check(t, v.Count == 2 && len(f.sent("dm")) == 1 && len(f.sent("public")) == 1, v)
	info, err := f.Inspect(f.ctx, trusted, v.ID)
	must(t, err)
	check(t, len(info.Audit) == 0 && info.Vote != nil && len(info.Deliveries) > 0, info)
	f.d.OnChange = func(a community.Change) community.Outcome {
		if a.Guild == 6 {
			return community.Failed
		}
		return community.Done
	}
	partial, err := f.Revoke(f.ctx, trusted, 44, nil)
	must(t, err)
	check(t, partial.Count == 2 && partial.Phase == "partial", partial)
	f.d.OnChange = nil
	final, err := f.Revoke(f.ctx, trusted, 44, nil)
	must(t, err)
	check(t, final.Count == 0 && final.Phase == "revoked" && len(f.d.Changes) == 5, final)
}
