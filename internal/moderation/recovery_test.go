package moderation

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
)

type interruptedPlatform struct{ *sim.Discord }
type simulatedCrash struct{}

func (interruptedPlatform) Channel(context.Context, ID) (community.Channel, error) {
	panic(simulatedCrash{})
}

func crash(t *testing.T, fn func()) {
	t.Helper()
	defer func() {
		if _, ok := recover().(simulatedCrash); !ok {
			t.Fatal("expected controlled failure")
		}
	}()
	fn()
}

type interruptedLookup struct{ *sim.Discord }

func (d interruptedLookup) Member(ctx context.Context, guild, user ID) (community.Member, error) {
	if guild == 6 {
		panic(simulatedCrash{})
	}
	return d.Discord.Member(ctx, guild, user)
}

func TestInterruptedBeforeRolePlan(t *testing.T) {
	f := setup(t)
	f.Platform = interruptedLookup{f.d}
	crash(t, func() { f.Start(f.ctx, req("stop", 44)) })
	f.restart()
	must(t, f.ResumePending(f.ctx))
	r, err := f.Detail(f.ctx, owner, 1)
	must(t, err)
	check(t, r.Phase == "failed" && r.Count == 0 && len(r.Actions) == 0 && len(f.d.Changes) == 0, r)
	check(t, f.count("SELECT count(*) FROM target_locks") == 0, "target still locked")
	check(t, len(r.Results) == 2 && r.Results[0].Guild == 1 && r.Results[1].Guild == 6, r.Results)
	for _, g := range r.Results {
		check(t, g.Op == "remove" && g.Summary == "中断未执行", g)
	}
}

func TestCommittedCaseResumesPlannedOnly(t *testing.T) {
	f := setup(t)
	f.Platform = interruptedPlatform{f.d}
	crash(t, func() { f.Start(f.ctx, req("commit", 44)) })
	check(t, f.count("SELECT count(*) FROM deliveries WHERE state='queued'") == 7, "not scheduled with commit")
	f.restart()
	check(t, len(f.d.Changes) == 2 && len(f.d.Sent) == 0, "recovery issued external writes")
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if err := f.ResumePending(f.ctx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	f.restart()
	must(t, f.ResumePending(f.ctx))
	r, err := f.Detail(f.ctx, owner, 1)
	must(t, err)
	check(t, len(f.d.Changes) == 2 && r.Count == 1 && r.Phase == "active" && len(f.d.Sent) == 7 && len(f.sent("dm")) == 1 && len(f.sent("public")) == 1 && len(f.sent("vote")) == 1, r)
	check(t, f.count("SELECT count(*) FROM evidence") == 2 && f.count("SELECT count(*) FROM votes") == 1, "missing links")
	for _, card := range f.sent("card") {
		check(t, strings.Contains(card.Text, "快照 https://"), card.Text)
	}
}

func TestInFlightReceiptNeverReplayed(t *testing.T) {
	f := setup(t)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "dm" {
			panic(simulatedCrash{})
		}
		return good(d)
	}
	crash(t, func() { f.Start(f.ctx, req("lost", 44)) })
	f.d.OnSend = nil
	f.restart()
	must(t, f.ResumePending(f.ctx))
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("dm")) == 1 && len(f.sent("vote")) == 1 && len(f.sent("public")) == 1, f.d.Sent)
	check(t, f.count("SELECT count(*) FROM deliveries WHERE kind='dm' AND state='unknown'") == 1, "unconfirmed DM incorrectly retried")
}

func TestTimeoutVisibleForImmediateReview(t *testing.T) {
	for _, reversal := range []bool{false, true} {
		f := setup(t)
		if reversal {
			f.start(req("original", 44))
		}
		ctx, cancel := context.WithCancel(f.ctx)
		f.d.OnChange = func(c community.Change) community.Outcome { cancel(); return community.Done }
		var report Report
		var err error
		if reversal {
			report, err = f.Revoke(ctx, owner, 44, nil)
		} else {
			report, err = f.Start(ctx, req("cut", 44))
		}
		cancel()
		check(t, err != nil && report.Phase == "review", report.Phase, err)
		before := len(f.d.Changes)
		list, err := f.Pending(f.ctx, owner)
		must(t, err)
		check(t, len(list) == 1 && f.count("SELECT count(*) FROM target_locks") == 1, list)
		check(t, f.count("SELECT count(*) FROM role_actions WHERE state='interrupted'") == 1, "unstarted items must stay interrupted")
		must(t, f.ResumePending(f.ctx))
		report, err = f.Resolve(f.ctx, owner, list[0], true, "审计记录")
		must(t, err)
		check(t, len(f.d.Changes) == before && f.count("SELECT count(*) FROM target_locks") == 0 && len(f.sent("dm")) == 1, report)
		f.restart()
		must(t, f.ResumePending(f.ctx))
		check(t, len(f.d.Changes) == before && len(f.sent("dm")) == 1, "duplicated after restart")
	}
}

func TestRecoveredVoteKeepsPanel(t *testing.T) {
	f := setup(t)
	f.sql("CREATE TEMP TRIGGER stop_vote BEFORE INSERT ON votes BEGIN SELECT RAISE(ABORT,'write error'); END")
	r, err := f.Start(f.ctx, req("vote", 44))
	check(t, err != nil && r.Effective && len(f.sent("vote")) == 1, err)
	f.restart()
	v, err := f.VoteStatus(f.ctx, owner, r.ID)
	must(t, err)
	check(t, v.Panel != 0 && v.State == "pending", v)
	_, err = f.Cast(f.ctx, owner, r.ID, v.Channel, v.Panel, true)
	must(t, err)
	f.restart()
	v, err = f.Cast(f.ctx, other, r.ID, v.Channel, v.Panel, true)
	must(t, err)
	check(t, v.State == "deleted" && len(f.sent("vote")) == 1 && len(f.sent("delete_original")) == 1, v)
}

func TestCardTransitionsAndMissingDestination(t *testing.T) {
	f := setup(t)
	delete(f.d.Channels, 72)
	r := f.start(appt("waiting", 44))
	cards := f.sent("edit_card_waiting")
	check(t, r.Phase == "waiting" && len(cards) == 1 && strings.Contains(cards[0].Text, "等待执行") && cards[0].Message != 0, cards)
	check(t, f.count("SELECT count(*) FROM deliveries WHERE state='failed' AND target='72' AND detail LIKE '%管理频道%'") == 2, r.Deliveries)
	f.now = f.now.Add(3 * time.Minute)
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("edit_card_expired")) == 1 && len(f.d.Changes) == 0 && len(f.sent("snapshot")) == 1, f.d.Sent)
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("edit_card_expired")) == 1, "duplicate edit")
}

func TestRecoveredTargetsOnlyNarrow(t *testing.T) {
	f := setup(t)
	f.Platform = interruptedPlatform{f.d}
	crash(t, func() { f.Start(f.ctx, req("narrow", 44)) })
	g := f.cfg.Guilds[1]
	g.Logs = []ID{71, 74}
	g.Vote = 74
	f.cfg.Guilds[1] = g
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("snapshot")) == 1 && f.sent("snapshot")[0].Channel == 71 && len(f.sent("vote")) == 0, f.d.Sent)
	_, err := f.Start(f.ctx, req("narrow", 44))
	check(t, errors.Is(err, ErrDuplicate), err)
}

func TestRevokeFencesUnsentNotifications(t *testing.T) {
	f := setup(t)
	entered, release, restoring := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var started, restored sync.Once
	ctx, cancel := context.WithTimeout(f.ctx, 5*time.Second)
	defer cancel()
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "snapshot" {
			started.Do(func() {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
				}
			})
		}
		return good(d)
	}
	f.d.OnChange = func(c community.Change) community.Outcome {
		if c.Restore {
			restored.Do(func() { close(restoring) })
		}
		return community.Done
	}
	result := make(chan error, 2)
	go func() { _, err := f.Start(ctx, req("stale", 44)); result <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	go func() { _, err := f.Revoke(ctx, owner, 44, nil); result <- err }()
	select {
	case <-restoring:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(release)
	must(t, <-result)
	must(t, <-result)
	f.restart()
	must(t, f.ResumePending(f.ctx))
	check(t, len(f.sent("dm"))+len(f.sent("public"))+len(f.sent("vote")) == 0, "sent a success notice after reversal")
	check(t, f.count("SELECT count(*) FROM deliveries WHERE state='skipped'") == 3, "missing superseded receipts")
}

func TestMissingAndPartialEvidenceRecovery(t *testing.T) {
	f := setup(t)
	f.sql("CREATE TEMP TRIGGER break_links BEFORE INSERT ON evidence BEGIN SELECT RAISE(ABORT,'missing link'); END")
	r, err := f.Start(f.ctx, req("reference", 44))
	check(t, err != nil && r.Effective, err)
	check(t, f.count("SELECT count(*) FROM evidence") == 0, "unexpected link")
	f.restart()
	check(t, f.count("SELECT count(*) FROM evidence WHERE card<>'0' AND snapshot<>'0'") == 2, "lost confirmed reference")
	f.sql("UPDATE evidence SET card='0' WHERE channel='71'")
	f.sql("UPDATE evidence SET snapshot='0' WHERE channel='72'")
	f.restart()
	check(t, f.count("SELECT count(*) FROM evidence WHERE card<>'0' AND snapshot<>'0'") == 2, "partially repaired")
	check(t, len(f.sent("card")) == 2 && len(f.sent("snapshot")) == 2, "repeated evidence send")
}
