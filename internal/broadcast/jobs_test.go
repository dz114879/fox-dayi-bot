package broadcast

import (
	"context"
	"errors"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var owner = Principal{Guild: 10, User: 1, Name: "站长"}
var trusted = Principal{Guild: 10, User: 2, Roles: []ID{3}, Name: "答疑甲"}

type fixture struct {
	*Engine
	d      *sim.Discord
	now    time.Time
	path   string
	alerts int
}

func setup(t *testing.T) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fox.sqlite")
	db, err := storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	d := sim.New()
	for _, g := range []ID{10, 20} {
		for _, p := range []Principal{owner, trusted} {
			d.Members[sim.Pair{Guild: g, User: p.User}] = community.Member{Present: true, Roles: p.Roles, Name: p.Name}
		}
		for _, ch := range []ID{g * 10, g*10 + 1} {
			d.Channels[ch] = community.Channel{ID: ch, Guild: g}
		}
	}
	c := &config.Config{Owner: 1, Guilds: map[ID]config.Guild{10: {Roles: []ID{3}}, 20: {Roles: []ID{3}}}}
	start, err := Beijing("2026-12-22 23:58")
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{Engine: New(db, c, d), path: path, d: d, now: start}
	f.Now = func() time.Time { return f.now }
	f.Alert = func(string, int64) { f.alerts++ }
	t.Cleanup(func() { f.DB.Close() })
	return f
}
func (f *fixture) restart(t *testing.T) {
	f.DB.Close()
	db, err := storage.Open(t.Context(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.DB = db
	if err = community.RecoverWorkers(t.Context(), db, true, false, f.Alert); err != nil {
		t.Fatal(err)
	}
	if err = f.Recover(t.Context(), f.now); err != nil {
		t.Fatal(err)
	}
}
func (f *fixture) fire(t *testing.T) error {
	work, err := f.Claim(t.Context(), f.now)
	if err != nil || work == nil {
		t.Fatal("expected to claim", err)
	}
	return work(t.Context())
}

func TestPermissionsAndTargets(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	s := Spec{Targets: []ID{100, 101}, Body: "禁止提及 @everyone", Period: 10 * time.Minute}
	for _, p := range []Principal{trusted, {Guild: 10, User: 7}} {
		if _, err := f.Create(ctx, p, s); !errors.Is(err, community.ErrDenied) {
			t.Fatal("empty allow", err)
		}
	}
	if err := f.Allow(ctx, trusted, 100, true); err == nil {
		t.Fatal("allow bypass")
	}
	if err := f.Allow(ctx, owner, 200, true); err == nil {
		t.Fatal("cross guild")
	}
	if _, err := f.Create(ctx, owner, Spec{Targets: []ID{200}, Body: "hi", Period: time.Minute}); err == nil {
		t.Fatal("owner bypassed guild")
	}
	for _, ch := range s.Targets {
		if err := f.Allow(ctx, owner, ch, true); err != nil {
			t.Fatal(err)
		}
	}
	s.Period = 9 * time.Minute
	if _, err := f.Create(ctx, trusted, s); err == nil {
		t.Fatal("short")
	}
	s.Period = 10 * time.Minute
	s.First = true
	job, err := f.Create(ctx, trusted, s)
	if err != nil || len(f.d.Sent) != 2 || !strings.Contains(f.d.Sent[0].Text, "由 答疑甲 配置的定时广播") {
		t.Fatal(job, err)
	}
	if _, err = f.Get(ctx, Principal{Guild: 20, User: 1}, job.ID); err == nil {
		t.Fatal("cross-guild read")
	}
	if _, err = f.NowOnce(ctx, Principal{Guild: 10, User: 22, Roles: []ID{3}}, job.ID, job.Revision); err == nil {
		t.Fatal("not author")
	}
	if err = f.Allow(ctx, owner, 101, false); err != nil {
		t.Fatal(err)
	}
	f.now = job.At
	if err = f.fire(t); !errors.Is(err, community.ErrDenied) || len(f.d.Sent) != 2 || f.alerts != 1 {
		t.Fatal("partial despite removal", err)
	}
	paused, err := f.Get(ctx, trusted, job.ID)
	if err != nil || paused.Status != "paused" {
		t.Fatal(paused, err)
	}
	if err = f.Change(ctx, owner, job.ID, paused.Revision, "resume", Spec{}); !errors.Is(err, community.ErrDenied) {
		t.Fatal("borrowed owner privileges", err)
	}
	if err = f.Allow(ctx, owner, 101, true); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(23 * time.Minute)
	if err = f.Change(ctx, owner, job.ID, paused.Revision, "resume", Spec{}); err != nil {
		t.Fatal(err)
	}
	next, _ := f.Next(ctx)
	if !next.Equal(job.At.Add(30 * time.Minute)) {
		t.Fatal(next)
	}
	f.d.Members[sim.Pair{Guild: 10, User: 2}] = community.Member{Present: true}
	current, err := f.Get(ctx, owner, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.NowOnce(ctx, owner, job.ID, current.Revision); !errors.Is(err, community.ErrDenied) {
		t.Fatal(err)
	}
}

func TestClockPersistence(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	due := f.now.Add(time.Minute)
	one, err := f.Create(ctx, owner, Spec{Targets: []ID{100}, Body: "one", At: due})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.NowOnce(ctx, owner, one.ID, one.Revision); err != nil {
		t.Fatal(err)
	}
	next, _ := f.Next(ctx)
	if !next.Equal(due) {
		t.Fatal(next)
	}
	f.now = due
	work, err := f.Claim(ctx, due)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if again, err := f.Claim(ctx, due); err != nil || again != nil {
		t.Fatal("double claim")
	}
	if err = work(ctx); err != nil {
		t.Fatal(err)
	}
	if err = work(ctx); err == nil || len(f.d.Sent) != 2 {
		t.Fatal("replayed claimed job")
	}
	recurring, err := f.Create(ctx, owner, Spec{Targets: []ID{100}, Body: "interval", Period: 5 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.Create(ctx, owner, Spec{Targets: []ID{100}, Body: "missed", At: due.Add(2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(24*time.Hour + 2*time.Minute)
	f.restart(t)
	next, _ = f.Next(ctx)
	if !next.Equal(recurring.At.Add(24*time.Hour)) || len(f.d.Sent) != 2 {
		t.Fatal(next)
	}
	f.now = next
	f.d.ReadError = errors.New("transient")
	if err = f.fire(t); err == nil || len(f.d.Sent) != 2 {
		t.Fatal(err)
	}
	f.d.ReadError = nil
	f.now = f.now.Add(5 * time.Minute)
	if err = f.fire(t); err != nil || len(f.d.Sent) != 3 {
		t.Fatal(err)
	}
}

func TestOutcomesAndLifecycle(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Channel == 100 {
			return community.Receipt{Outcome: community.Unknown}
		}
		return community.Receipt{Outcome: community.Failed}
	}
	job, err := f.Create(ctx, owner, Spec{Targets: []ID{100, 101}, Body: "msg", Period: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.NowOnce(ctx, owner, job.ID, job.Revision); err != nil {
		t.Fatal(err)
	}
	f.restart(t)
	if c, err := f.Stats(ctx, owner, job.ID); err != nil || c.Failed != 1 || c.Unknown != 1 || c.Done != 0 {
		t.Fatal(c, err)
	}
	if n, more, err := f.List(ctx, owner, "msg", 0); err != nil || more || len(n) != 1 {
		t.Fatal(n, err)
	}
	f.now = job.At
	work, err := f.Claim(ctx, f.now)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if err = f.Change(ctx, owner, job.ID, job.Revision, "delete", Spec{}); err == nil {
		t.Fatal("stale delete")
	}
	j, _ := f.Get(ctx, owner, job.ID)
	if err = f.Change(ctx, owner, j.ID, j.Revision, "edit", Spec{Targets: []ID{101}, Body: "edited", Period: time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err = work(ctx); !errors.Is(err, storage.ErrChanged) || len(f.d.Sent) != 2 {
		t.Fatal("stale job sent", err)
	}
	j, _ = f.Get(ctx, owner, job.ID)
	if err = f.Change(ctx, owner, j.ID, j.Revision, "delete", Spec{}); err != nil {
		t.Fatal(err)
	}
	if next, _ := f.Next(ctx); !next.IsZero() {
		t.Fatal(next)
	}
}

func TestNoReplayAfterInterruption(t *testing.T) {
	ctx := t.Context()
	f := setup(t)
	j, err := f.Create(ctx, owner, Spec{Targets: []ID{100}, Body: "hello", At: f.now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	f.now = j.At
	job, err := f.Claim(ctx, f.now)
	if err != nil || job == nil {
		t.Fatal(err)
	}
	child, cancel := context.WithCancel(ctx)
	f.d.OnSend = func(community.Delivery) community.Receipt {
		cancel()
		return community.Receipt{Outcome: community.Done, ID: 123}
	}
	if job(child) == nil {
		t.Fatal("lost write reported as success")
	}
	f.restart(t)
	if next, _ := f.Next(ctx); !next.IsZero() {
		t.Fatal("replay")
	}
	c, err := f.Stats(ctx, owner, j.ID)
	if err != nil || c.Unknown != 1 || len(f.d.Sent) != 1 {
		t.Fatal(c, err)
	}
}

func TestInterruptedRoundTracksEveryTarget(t *testing.T) {
	f := setup(t)
	j, err := f.Create(t.Context(), owner, Spec{Body: "提醒", Targets: []ID{100, 101}, Period: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.d.OnSend = func(community.Delivery) community.Receipt {
		cancel()
		return community.Receipt{Outcome: community.Done, ID: 300}
	}
	if _, err = f.NowOnce(ctx, owner, j.ID, j.Revision); err == nil {
		t.Fatal("expected interrupted writeback")
	}
	f.restart(t)
	list, more, err := f.Records(t.Context(), owner, j.ID, 0)
	if err != nil || more || len(list) != 2 || list[0].Outcome != community.Unknown || list[1].Outcome != community.Skipped || len(f.d.Sent) != 1 {
		t.Fatal(list, err)
	}
	if _, _, err = f.Records(t.Context(), trusted, j.ID, 0); !errors.Is(err, community.ErrDenied) {
		t.Fatal("other author's history", err)
	}
}
