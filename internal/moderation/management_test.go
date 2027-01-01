package moderation

import (
	"errors"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

func delegatedCase(t *testing.T) (*fixture, Request) {
	f := setup(t)
	source, host := f.cfg.Guilds[6], f.cfg.Guilds[1]
	source.Management, host.Vote = 1, 72
	f.cfg.Guilds[6], f.cfg.Guilds[1] = source, host
	f.d.Channels[64] = community.Channel{Guild: 6, ID: 64}
	f.d.Members[sim.Pair{Guild: 6, User: 2}] = community.Member{Present: true}
	r := req("delegated", 44)
	r.Source.Guild, r.Source.Channel = 6, 64
	r.Actor.Guild, r.Actor.Roles = 6, nil
	return f, r
}

func TestDelegatedVoteSurvivesLostPanelLink(t *testing.T) {
	f, req := delegatedCase(t)
	f.sql("CREATE TEMP TRIGGER stop_vote BEFORE INSERT ON votes BEGIN SELECT RAISE(ABORT,'write error'); END")
	r, err := f.Start(f.ctx, req)
	check(t, err != nil && r.Effective && len(f.sent("vote")) == 1, err)
	f.restart()
	v, err := f.VoteStatus(f.ctx, trusted, r.ID)
	must(t, err)
	check(t, v.Guild == 1 && v.Channel == 72 && v.Panel != 0, v)
	for _, p := range []Principal{req.Actor, {Guild: 1, User: req.Actor.User}} {
		_, err = f.Cast(f.ctx, p, r.ID, v.Channel, v.Panel, true)
		check(t, errors.Is(err, community.ErrDenied), err)
	}
	v, err = f.Cast(f.ctx, trusted, r.ID, v.Channel, v.Panel, true)
	must(t, err)
	check(t, v.Yes == 1, v)
	f.restart()
	f.Guilds = func() []string { return []string{"1"} }
	_, err = f.Cast(f.ctx, other, r.ID, v.Channel, v.Panel, true)
	check(t, errors.Is(err, community.ErrUnavailable) && len(f.sent("delete_original")) == 0, err)
	f.Guilds = func() []string { return []string{"1", "6"} }
	v, err = f.Cast(f.ctx, other, r.ID, v.Channel, v.Panel, true)
	must(t, err)
	f.restart()
	must(t, f.ResumePending(f.ctx))
	deleted, edited := f.sent("delete_original"), f.sent("edit_vote")
	check(t, v.State == "deleted" && len(deleted) == 1 && deleted[0].Guild == 6 && deleted[0].Channel == 64 && deleted[0].Message == 555, deleted)
	check(t, len(edited) == 1 && edited[0].Guild == 1 && edited[0].Channel == 72 && edited[0].Message == v.Panel, edited)
	check(t, len(f.sent("vote")) == 1 && len(f.sent("snapshot")) == 2 && len(f.sent("clear_snapshot")) == 0, f.d.Sent)
}

func TestDelegatedAppointmentAndReversal(t *testing.T) {
	f, req := delegatedCase(t)
	req.Mode, req.Delay, req.ConfirmedBy = Appointment, "2m", 0
	r := f.start(req)
	check(t, r.Phase == "waiting" && len(f.sent("card")) == 2 && len(f.sent("snapshot")) == 2, r)
	for _, card := range f.sent("card") {
		check(t, card.Guild == 1 && strings.Contains(card.Text, "/channels/6/64/555") && strings.Contains(card.Text, "/channels/1/"+card.Channel.String()+"/"), card)
	}
	f.restart()
	f.now = f.now.Add(2 * time.Minute)
	work, err := f.Claim(f.ctx, f.now)
	must(t, err)
	check(t, work != nil, "missed appointment")
	must(t, work(f.ctx))
	check(t, len(f.d.Changes) == 2 && len(f.sent("snapshot")) == 2 && len(f.sent("edit_card_active")) == 2, f.d.Sent)
	check(t, len(f.sent("receipt_active")) == 1 && len(f.sent("public")) == 1 && f.sent("public")[0].Channel == 64, f.d.Sent)
	_, err = f.Revoke(f.ctx, trusted, 44, nil)
	check(t, errors.Is(err, community.ErrDenied), "host must not gain source reversal rights", err)
	_, err = f.Revoke(f.ctx, req.Actor, 44, nil)
	must(t, err)
	check(t, len(f.sent("reverse_1_revoked")) == 2, f.d.Sent)
	for _, d := range f.d.Sent {
		check(t, d.Source.Guild == 6, d)
		switch d.Kind {
		case "receipt_active", "dm", "public", "appointment":
			check(t, d.Guild == 6, d)
		default:
			check(t, d.Guild == 1 && (d.Channel == 71 || d.Channel == 72), d)
		}
	}
}

func TestDelegatedDeliveryRejectsWrongGuildAndReassignment(t *testing.T) {
	f, req := delegatedCase(t)
	f.d.Channels[72] = community.Channel{Guild: 6, ID: 72}
	f.start(req)
	check(t, len(f.sent("snapshot")) == 1 && f.sent("snapshot")[0].Channel == 71 && len(f.sent("card")) == 1 && len(f.sent("vote")) == 0, f.d.Sent)
	check(t, f.count("SELECT count(*) FROM deliveries WHERE state='failed' AND target='72'") == 3, "wrong host accepted")

	f, req = delegatedCase(t)
	f.Platform = interruptedPlatform{f.d}
	crash(t, func() { f.Start(f.ctx, req) })
	source := f.cfg.Guilds[6]
	source.Management, source.Logs, source.Vote = 0, []ID{64}, 64
	f.cfg.Guilds[6] = source
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("public")) == 1 && len(f.sent("dm")) == 1 && len(f.d.Sent) == 2, f.d.Sent)
	check(t, f.count("SELECT count(*) FROM deliveries WHERE state='failed' AND target IN ('71','72')") == 5, "queued writes followed new route")
}

func TestImportedReversalUsesKnownSourceOnly(t *testing.T) {
	for _, guild := range []string{"6", "0"} {
		f, _ := delegatedCase(t)
		f.sql(`INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,created_ms,updated_ms,source)
		VALUES('44','2','` + guild + `','0','0','legacy','','','[]','active',1,1,1,'legacy.local')`)
		f.sql(`INSERT INTO role_actions(case_id,op,guild,role_id,state,changed_ms) VALUES(1,'remove','6','62','done',1)`)
		r, err := f.Revoke(f.ctx, owner, 44, nil)
		must(t, err)
		if guild == "0" {
			check(t, r.ManagementGuild == 0 && len(f.d.Sent) == 0, "unknown source must not follow owner", r)
		} else {
			check(t, r.ManagementGuild == 1 && len(f.sent("reverse_1_revoked")) == 2, r)
		}
	}
}

func TestDelegatedTargetsCannotFollowConfigurationChanges(t *testing.T) {
	f, req := delegatedCase(t)
	r := f.start(req)
	v, err := f.VoteStatus(f.ctx, owner, r.ID)
	must(t, err)
	_, err = f.Cast(f.ctx, trusted, r.ID, v.Channel, v.Panel, true)
	must(t, err)
	req.Nonce, req.Source.Author, req.Mode, req.Delay, req.ConfirmedBy = "scheduled", 45, Appointment, "2m", 0
	f.start(req)
	before := len(f.d.Changes)
	source := f.cfg.Guilds[6]
	source.Management, source.Logs, source.Vote = 0, []ID{64}, 64
	f.cfg.Guilds[6] = source
	f.restart()
	_, err = f.Cast(f.ctx, other, r.ID, v.Channel, v.Panel, true)
	check(t, errors.Is(err, storage.ErrChanged) && f.count("SELECT count(*) FROM ballots") == 1 && len(f.sent("delete_original")) == 0, err)
	f.now = f.now.Add(2 * time.Minute)
	work, err := f.Claim(f.ctx, f.now)
	must(t, err)
	check(t, work != nil, "missing job")
	must(t, work(f.ctx))
	check(t, len(f.d.Changes) == before && len(f.sent("vote")) == 1 && len(f.sent("edit_card_failed")) == 0 && f.count("SELECT count(*) FROM target_locks") == 0, f.d.Sent)
}
