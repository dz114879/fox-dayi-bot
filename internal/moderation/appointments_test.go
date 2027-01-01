package moderation

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

func TestBookingNeedsNativePair(t *testing.T) {
	for _, delay := range []string{"0m", "121m", "3h", "60s", "1m30s", "1.5h", "01m", "1H", ""} {
		_, err := Delay(delay)
		check(t, err != nil, delay)
	}
	for _, delay := range []string{"1m", "120m", "1h", "2h"} {
		_, err := Delay(delay)
		must(t, err)
	}
	f := setup(t)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		r := good(d)
		if d.Channel == 71 {
			r.Snapshot = false
		} else if d.Kind == "card" {
			r.Outcome = community.Unknown
			r.ID = 0
		}
		return r
	}
	v, err := f.Start(f.ctx, appt("broken", 44))
	check(t, errors.Is(err, ErrEvidence) && v.Phase == "failed" && !v.Effective, err, v)
	check(t, f.count("SELECT count(*) FROM target_locks") == 0 && f.alerts.Load() > 0, "lock survived")
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Channel == 72 {
			return community.Receipt{Outcome: community.Failed}
		}
		return good(d)
	}
	v = f.start(appt("valid", 44))
	check(t, v.Phase == "waiting" && len(f.d.Changes) == 0, v)
	_, err = f.Revoke(f.ctx, owner, 44, nil)
	check(t, errors.Is(err, ErrLocked), err)
	listing, err := f.Appointments(f.ctx, other)
	must(t, err)
	check(t, len(listing) == 1 && listing[0].ID == v.ID, listing)
	_, err = f.Cancel(f.ctx, other, v.ID)
	check(t, errors.Is(err, community.ErrDenied), err)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "clear_card" {
			return community.Receipt{Outcome: community.Failed}
		}
		return good(d)
	}
	reports, err := f.Cancel(f.ctx, owner, v.ID)
	must(t, err)
	check(t, len(reports) == 1 && reports[0].Phase == "canceled", reports)
	check(t, len(f.sent("clear_snapshot")) == 1 && len(f.sent("clear_card")) == 1 && f.sent("clear_card")[0].Message != 555, "cleanup scope")
	f.restart()
	next, err := f.Next(f.ctx)
	must(t, err)
	check(t, next.IsZero(), next)
	replacement := f.start(appt("replacement", 44))
	check(t, replacement.ID != v.ID && replacement.Phase == "waiting", replacement)
}
func TestDueIntersectsAndChecksActor(t *testing.T) {
	f := setup(t)
	v := f.start(appt("job", 44))
	f.now = f.now.Add(time.Minute)
	f.restart()
	next, err := f.Next(f.ctx)
	must(t, err)
	check(t, next.UnixMilli() == v.DueMS, next)
	work, err := f.Claim(f.ctx, f.now)
	must(t, err)
	check(t, work == nil, "early claim")
	g := f.cfg.Guilds[1]
	g.Remove = []ID{11, 80}
	g.Group = "b"
	f.cfg.Guilds[1] = g
	f.now = f.now.Add(time.Minute)
	work, err = f.Claim(f.ctx, f.now)
	must(t, err)
	check(t, work != nil, "due job")
	_, err = f.Cancel(f.ctx, owner, v.ID)
	check(t, errors.Is(err, storage.ErrChanged), err)
	must(t, work(f.ctx))
	actual, err := f.Detail(f.ctx, trusted, v.ID)
	must(t, err)
	check(t, actual.Phase == "active" && len(f.d.Changes) == 1 && f.d.Changes[0].Role == 11, actual)
	check(t, len(f.sent("snapshot")) == 2 && len(f.sent("edit_card_active")) == 2 && len(f.sent("receipt_active")) == 1, "evidence sent twice or receipt missing")
	for i := range 3 {
		f := setup(t)
		v = f.start(appt("job", 44))
		f.now = f.now.Add(3 * time.Minute)
		switch i {
		case 0:
			delete(f.cfg.Guilds, 1)
		case 1:
			f.d.ReadError = community.ErrUnavailable
		case 2:
			f.d.Members[sim.Pair{Guild: 1, User: 2}] = community.Member{Present: true}
		}
		work, err = f.Claim(f.ctx, f.now)
		must(t, err)
		must(t, work(f.ctx))
		r, err := f.report(f.ctx, v.ID)
		must(t, err)
		check(t, r.Phase == "failed" && len(f.d.Changes) == 0 && f.count("SELECT count(*) FROM target_locks") == 0 && f.alerts.Load() > 0, r)
	}
}
func TestRestartNeverReplays(t *testing.T) {
	f := setup(t)
	f.start(appt("early", 44))
	f.start(appt("lost", 45))
	f.start(appt("intent", 46))
	f.sql("UPDATE cases SET phase='preparing' WHERE user_id='45'")
	f.sql("UPDATE cases SET phase='executing' WHERE user_id='46'")
	for i, s := range []string{"done", "intent", "planned"} {
		f.sql(fmt.Sprintf("INSERT INTO role_actions(case_id,op,guild,role_id,state,changed_ms) VALUES(3,'remove','1','%d','%s',100)", 11+i, s))
	}
	f.now = f.now.Add(time.Hour)
	f.restart()
	f.restart()
	check(t, len(f.d.Changes) == 0 && len(f.sent("dm")) == 0, "replayed change")
	for i, phase := range []string{"expired", "canceled", "review"} {
		c, err := f.Detail(f.ctx, owner, int64(i+1))
		must(t, err)
		check(t, c.Phase == phase, c)
		if i == 2 {
			check(t, c.Count == 1 && c.Serial == 1 && c.Actions[1].State == "unknown" && c.Actions[2].State == "interrupted", c)
		}
	}
	check(t, f.count("SELECT count(*) FROM target_locks") == 1, "wrong lock count")
	f.start(req("next", 44))
	f.start(req("new", 45))
	_, err := f.Start(f.ctx, req("busy", 46))
	check(t, errors.Is(err, ErrLocked), err)
}
func TestCancelBatchAndClaimRace(t *testing.T) {
	f := setup(t)
	first := f.start(appt("first", 44))
	second := f.start(appt("second", 45))
	a := appt("other", 46)
	a.Actor = other
	last := f.start(a)
	_, err := f.CancelMineIfSame(f.ctx, trusted, []int64{first.ID})
	check(t, errors.Is(err, storage.ErrChanged), "stale batch must not cancel a new booking")
	all, err := f.CancelMineIfSame(f.ctx, trusted, []int64{first.ID, second.ID})
	must(t, err)
	check(t, len(all) == 2, all)
	list, err := f.Appointments(f.ctx, owner)
	must(t, err)
	check(t, len(list) == 1 && list[0].ID == last.ID, list)
	f.now = f.now.Add(2 * time.Minute)
	var won atomic.Int64
	var wg sync.WaitGroup
	wg.Go(func() {
		if _, err := f.Cancel(f.ctx, owner, last.ID); err == nil {
			won.Add(1)
		}
	})
	for range 10 {
		wg.Go(func() {
			run, err := f.Claim(f.ctx, f.now)
			if err != nil {
				t.Error(err)
			}
			if run != nil {
				won.Add(1)
				if err = run(f.ctx); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Wait()
	check(t, won.Load() == 1, won.Load())
	f.restart()
	check(t, f.count("SELECT count(*) FROM target_locks") == 0, "claimed and canceled")
}
func TestBallotsSurviveRestartAndTerminal(t *testing.T) {
	for _, out := range []community.Outcome{community.Done, community.Failed, community.Unknown} {
		f := setup(t)
		f.d.OnSend = func(d community.Delivery) community.Receipt {
			if d.Kind == "delete_original" {
				return community.Receipt{Outcome: out}
			}
			return good(d)
		}
		r := f.start(req("once", 44))
		v, err := f.VoteStatus(f.ctx, trusted, r.ID)
		must(t, err)
		_, err = f.Cast(f.ctx, visitor, r.ID, 73, v.Panel, true)
		check(t, errors.Is(err, community.ErrDenied), err)
		_, err = f.Cast(f.ctx, trusted, r.ID, 73, v.Panel+1, true)
		check(t, errors.Is(err, community.ErrDenied), err)
		v, err = f.Cast(f.ctx, trusted, r.ID, 73, v.Panel, true)
		must(t, err)
		check(t, v.Yes == 1 && v.State == "pending", v)
		_, err = f.Cast(f.ctx, trusted, r.ID, 73, v.Panel, false)
		check(t, errors.Is(err, ErrDuplicate), err)
		f.restart()
		v, err = f.Cast(f.ctx, owner, r.ID, 73, v.Panel, true)
		must(t, err)
		state := string(out)
		if out == community.Done {
			state = "deleted"
		}
		check(t, v.State == state && v.Yes == 2, v)
		_, err = f.Cast(f.ctx, other, r.ID, 73, v.Panel, false)
		check(t, errors.Is(err, storage.ErrChanged), err)
		f.restart()
		list := f.sent("delete_original")
		check(t, len(list) == 1 && list[0].Message == 555 && list[0].Channel == 74 && len(f.sent("clear_snapshot")) == 0, list)
		r, err = f.Detail(f.ctx, owner, r.ID)
		must(t, err)
		check(t, r.Effective && r.Count == 1, r)
	}
}
func TestVetoRaceAndIntent(t *testing.T) {
	f := setup(t)
	for i, u := range []ID{44, 45, 46} {
		r := f.start(req(fmt.Sprint(i), u))
		v, err := f.VoteStatus(f.ctx, owner, r.ID)
		must(t, err)
		if i == 0 {
			v, err = f.Cast(f.ctx, trusted, r.ID, 73, v.Panel, false)
			must(t, err)
			check(t, v.State == "vetoed" && len(f.sent("delete_original")) == 0, v)
			continue
		}
		if i == 1 {
			f.sql("UPDATE votes SET state='deleting' WHERE case_id=2")
			f.restart()
			v, err = f.VoteStatus(f.ctx, owner, r.ID)
			must(t, err)
			check(t, v.State == "unknown" && len(f.sent("delete_original")) == 0, v)
			continue
		}
		v, err = f.Cast(f.ctx, owner, r.ID, 73, v.Panel, true)
		must(t, err)
		var wg sync.WaitGroup
		var count atomic.Int64
		for _, p := range []Principal{trusted, other} {
			wg.Go(func() {
				if _, err := f.Cast(f.ctx, p, r.ID, 73, v.Panel, p.User == 2); err == nil {
					count.Add(1)
				}
			})
		}
		wg.Wait()
		v, err = f.VoteStatus(f.ctx, owner, r.ID)
		must(t, err)
		check(t, count.Load() == 1 && (v.State == "deleted" && len(f.sent("delete_original")) == 1 || v.State == "vetoed" && len(f.sent("delete_original")) == 0), v)
	}
}
func TestScheduledTemplateValidation(t *testing.T) {
	_, err := New(nil, &config.Config{Templates: t.TempDir()}, nil)
	check(t, err != nil, err)
}

func TestRemovedOriginReleasesReservation(t *testing.T) {
	f := setup(t)
	c := f.start(appt("removed", 44))
	f.now = f.now.Add(time.Minute)
	sent := len(f.d.Sent)
	f.Guilds = func() []string { return []string{"6", "7"} }
	must(t, f.Recover(f.ctx, f.now))
	check(t, f.count("SELECT count(*) FROM target_locks") == 1, "disconnected guild lost its reservation")

	delete(f.cfg.Guilds, 1)
	f.sql(`CREATE TRIGGER reject_release BEFORE DELETE ON target_locks BEGIN SELECT RAISE(ABORT,'locked'); END`)
	check(t, f.Recover(f.ctx, f.now) != nil, "ignored failed release")
	check(t, f.count("SELECT count(*) FROM cases WHERE phase='waiting'") == 1, "partial cancellation")
	f.sql("DROP TRIGGER reject_release")
	f.restart()
	f.Guilds = func() []string { return []string{"6", "7"} }
	r, err := f.report(f.ctx, c.ID)
	must(t, err)
	check(t, r.Phase == "canceled" && !r.Effective && r.Count == 0, r)
	check(t, f.count("SELECT count(*) FROM case_results WHERE summary LIKE '%移出授权%'") == 1, "missing reason")
	check(t, f.count("SELECT count(*) FROM deliveries WHERE state='queued'") == 0 && len(f.d.Sent) == sent, "removed guild dispatch")
	check(t, f.count("SELECT count(*) FROM target_locks") == 0 && len(f.d.Changes) == 0, "orphaned reservation")
	f.now = f.now.Add(2 * time.Minute)
	work, err := f.Claim(f.ctx, f.now)
	must(t, err)
	check(t, work == nil, "canceled reservation ran")
	g := f.cfg.Guilds[6]
	g.Logs = []ID{61}
	f.cfg.Guilds[6] = g
	f.d.Channels[61] = community.Channel{Guild: 6, ID: 61}
	next := appt("new", 44)
	next.Actor.Guild, next.Source.Guild = 6, 6
	check(t, f.start(next).Phase == "waiting", "target still blocked in another guild")
}
