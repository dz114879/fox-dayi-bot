package jobs

import (
	"context"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

func TestSharedClockSlowDeliveryAndRecovery(t *testing.T) {
	t.Run("earlier", func(t *testing.T) { sharedClock(t, false) })
	t.Run("simultaneous", func(t *testing.T) { sharedClock(t, true) })
}

func sharedClock(t *testing.T, simultaneous bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "jobs.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var at atomic.Int64
	at.Store(time.Now().UnixMilli())
	now := func() time.Time { return time.UnixMilli(at.Load()) }
	cfg := &config.Config{Owner: 1, Guilds: map[community.ID]config.Guild{10: {Logs: []community.ID{99}, Remove: []community.ID{7}}}}
	bot := sim.New()
	for _, id := range []sim.ID{99, 101, 102} {
		bot.Channels[id] = community.Channel{Guild: 10, ID: id}
	}
	bot.Members[sim.Pair{Guild: 10, User: 1}] = community.Member{Present: true}
	bot.Members[sim.Pair{Guild: 10, User: 42}] = community.Member{Present: true, Roles: []sim.ID{7}}
	actor := community.Principal{Guild: 10, User: 1}
	if _, err = db.Exec("INSERT INTO deliveries(scope,kind,target,state,updated_ms) VALUES('previous','card','99','intent',1)"); err != nil {
		t.Fatal(err)
	}
	var recovered atomic.Int64
	if err := sim.SeedNotices(ctx, db); err != nil {
		t.Fatal(err)
	}
	job, err := Open(ctx, db, cfg, bot, now, func(code string, _ int64) {
		if code == "delivery_unknown" {
			recovered.Add(1)
		}
	})
	if err != nil || recovered.Load() != 1 || len(bot.Sent) != 0 {
		t.Fatal(err, recovered.Load())
	}
	pending, err := job.Moderation.Start(ctx, moderation.Request{Nonce: "a", Actor: actor, ReasonKey: "third", Mode: moderation.Appointment, Source: community.Message{Author: 42, Guild: 10, ID: 77, Channel: 101}, Delay: "1m"})
	if err != nil {
		t.Fatal(err)
	}
	started, release, receipt := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	bot.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "broadcast" {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
		if d.Kind == "receipt_active" {
			close(receipt)
		}
		return community.Receipt{Outcome: community.Done, ID: 808}
	}
	running, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan struct{})
	go func() { job.Run(running); close(done) }()
	due := now().Add(time.Second)
	if simultaneous {
		due = time.UnixMilli(pending.DueMS)
	}
	bc, err := job.Broadcast.Create(ctx, actor, broadcast.Spec{Body: "演练", At: due, Targets: []sim.ID{102}})
	if err != nil {
		t.Fatal(err)
	}
	at.Store(due.UnixMilli())
	job.clock.Wake()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first send never started")
	}
	if !simultaneous {
		at.Store(pending.DueMS)
		job.clock.Wake()
	}
	select {
	case <-receipt:
	case <-ctx.Done():
		t.Fatal("slow send blocked appointment")
	}
	r, err := job.Moderation.Detail(ctx, actor, pending.ID)
	if err != nil || r.Phase != "active" || r.Count != 1 {
		t.Fatal(r.ID, err)
	}
	unblock()
	for {
		n, err := job.Broadcast.Stats(ctx, actor, bc.ID)
		if err != nil {
			t.Fatal(err)
		}
		if n.Done == 1 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("writeback blocked")
		case <-time.After(2 * time.Millisecond):
		}
	}
	stop()
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("worker leak")
	}
	if len(bot.Changes) != 1 {
		t.Fatal(bot.Changes)
	}
}
