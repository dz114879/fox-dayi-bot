package moderation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

var (
	trusted = Principal{Guild: 1, User: 2, Roles: []ID{99}, Name: "测试员"}
	owner   = Principal{Guild: 1, User: 3, Name: "管理员"}
	other   = Principal{Guild: 1, User: 4, Roles: []ID{99}}
	visitor = Principal{Guild: 1, User: 5}
)

type fixture struct {
	*Engine
	t      *testing.T
	ctx    context.Context
	path   string
	cfg    *config.Config
	d      *sim.Discord
	now    time.Time
	alerts atomic.Int64
}

func setup(t *testing.T) *fixture {
	f := &fixture{t: t, ctx: t.Context(), path: filepath.Join(t.TempDir(), "db.sqlite"), now: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}
	f.cfg = &config.Config{Owner: 3, Guilds: map[ID]config.Guild{
		1: {Group: "a", Roles: []ID{99}, Remove: []ID{11, 12}, Logs: []ID{71, 72}, Vote: 73},
		6: {Group: "a", Users: []ID{2}, Remove: []ID{61, 62}},
		7: {Group: "b", Users: []ID{2}, Remove: []ID{70}},
	}}
	f.d = sim.New()
	for _, id := range []ID{71, 72, 73, 74} {
		f.d.Channels[id] = community.Channel{Guild: 1, ID: id}
	}
	for _, p := range []Principal{trusted, other, owner} {
		f.d.Members[sim.Pair{Guild: 1, User: p.User}] = community.Member{Present: true, Roles: p.Roles}
	}
	f.target(44)
	f.target(45)
	f.target(46)
	f.open()
	t.Cleanup(func() { f.DB.Close() })
	return f
}
func (f *fixture) target(id ID) {
	for _, g := range []ID{1, 6, 7} {
		f.d.Members[sim.Pair{Guild: g, User: id}] = community.Member{Present: true, Roles: []ID{g*10 + 1, 80}}
	}
}
func (f *fixture) open() {
	if f.Engine != nil {
		f.DB.Close()
	}
	db, err := storage.Open(f.ctx, f.path)
	must(f.t, err)
	must(f.t, sim.SeedNotices(f.ctx, db))
	f.Engine, err = New(db, f.cfg, f.d)
	must(f.t, err)
	f.Now = func() time.Time { return f.now }
	f.Alert = func(_ string, _ int64) { f.alerts.Add(1) }
}
func (f *fixture) restart() {
	f.open()
	must(f.t, community.RecoverWorkers(f.ctx, f.DB, false, true, f.Alert))
	must(f.t, f.Recover(f.ctx, f.now))
}
func req(n string, user ID) Request {
	return Request{Nonce: n, Actor: trusted, ReasonKey: "third", Source: community.Message{Guild: 1, Author: user, ID: 555, Channel: 74, Name: "测试目标"}, Mode: Normal, ConfirmedBy: 2}
}
func appt(n string, user ID) Request {
	r := req(n, user)
	r.Mode = Appointment
	r.Delay = "2m"
	r.ConfirmedBy = 0
	return r
}
func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func check(t *testing.T, b bool, values ...any) {
	t.Helper()
	if !b {
		t.Fatal(values...)
	}
}
func (f *fixture) sent(kind string) []community.Delivery {
	var list []community.Delivery
	for _, d := range f.d.Sent {
		if d.Kind == kind {
			list = append(list, d)
		}
	}
	return list
}
func (f *fixture) count(q string) int { var n int; must(f.t, f.DB.QueryRow(q).Scan(&n)); return n }
func (f *fixture) sql(s string)       { _, err := f.DB.Exec(s); must(f.t, err) }
func (f *fixture) start(r Request) Report {
	f.t.Helper()
	v, err := f.Start(f.ctx, r)
	must(f.t, err)
	return v
}
func good(d community.Delivery) community.Receipt {
	return community.Receipt{Outcome: community.Done, ID: 10000 + d.Channel*10 + ID(len(d.Kind)), Snapshot: d.Kind == "snapshot"}
}

func TestAuthorizationReasonsAndResults(t *testing.T) {
	f := setup(t)
	for _, mutate := range []func(*Request){
		func(r *Request) { r.Source.Guild = 6 }, func(r *Request) { r.Source.Bot = true }, func(r *Request) { r.Actor = visitor },
		func(r *Request) { r.ConfirmedBy = 4 }, func(r *Request) { r.ReasonKey = "" }, func(r *Request) { r.ReasonKey = "custom" }, func(r *Request) { r.Nonce = "" },
	} {
		r := req("denied", 44)
		mutate(&r)
		_, err := f.Start(f.ctx, r)
		check(t, err != nil, "accepted invalid request", r)
	}
	check(t, f.count("SELECT count(*) FROM cases") == 0 && len(f.d.Changes) == 0, "side effects")
	f.d.OnChange = func(a community.Change) community.Outcome {
		if a.Guild == 6 {
			return community.Failed
		}
		return community.Done
	}
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "dm" {
			return community.Receipt{Outcome: community.Unknown}
		}
		if d.Channel == 72 {
			return community.Receipt{Outcome: community.Failed}
		}
		return good(d)
	}
	r := req("single", 44)
	r.Mode = Remote
	r.ConfirmedBy = 0
	r.ReasonKey = "custom"
	r.Custom = "自定义原因"
	v := f.start(r)
	check(t, v.Phase == "active" && v.Serial == 1 && v.Count == 1 && v.Effective && len(v.Results) == 2 && len(v.Actions) == 2, v)
	check(t, len(f.d.Changes) == 2 && f.d.Changes[0].Attempt == 1 && f.d.Changes[0].ActionID > 0, f.d.Changes)
	check(t, slices.Equal(f.d.Members[sim.Pair{Guild: 1, User: 44}].Roles, []ID{80}), "unrelated role")
	check(t, len(f.sent("snapshot")) == 2 && len(f.sent("public")) == 1 && len(f.sent("vote")) == 1 && len(f.sent("dm")) == 1, f.d.Sent)
	body := f.sent("dm")[0].Text
	check(t, strings.Contains(body, "<@&11>") && !strings.Contains(body, "<@&61>") && strings.Contains(body, "自定义原因") && strings.Contains(body, "申诉"), body)
	check(t, f.count("SELECT count(*) FROM target_locks") == 0 && f.alerts.Load() > 0, "delivery failures must not freeze")
	_, err := f.Start(f.ctx, r)
	check(t, errors.Is(err, ErrDuplicate), err)
	f.restart()
	f.d.Members[sim.Pair{Guild: 6, User: 44}] = community.Member{}
	v = f.start(req("empty", 44))
	check(t, v.Phase == "failed" && v.Count == 1 && len(f.sent("vote")) == 1 && len(f.sent("dm")) == 1, v)
	page, err := f.History(f.ctx, other, 44, 0, 10)
	must(t, err)
	check(t, page.Effective == 1 && len(page.Cases) == 2 && page.Cases[0].Phase == "failed" && page.Cases[1].ID == 1, page)
	_, err = f.History(f.ctx, visitor, 44, 0, 10)
	check(t, errors.Is(err, community.ErrDenied), err)
}

func TestTargetLockAndPending(t *testing.T) {
	f := setup(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.d.OnChange = func(a community.Change) community.Outcome {
		once.Do(func() { close(entered); <-release })
		if a.Guild == 6 {
			return community.Unknown
		}
		return community.Done
	}
	done := make(chan error, 1)
	go func() { _, err := f.Start(f.ctx, req("first", 44)); done <- err }()
	<-entered
	var wg sync.WaitGroup
	var rejected atomic.Int64
	for i := range 20 {
		wg.Go(func() {
			r := req(fmt.Sprint(i), 44)
			if i%2 == 0 {
				r = appt(r.Nonce, 44)
			}
			if i%3 == 0 {
				r.Source.Guild = 6
				r.Actor.Guild = 6
			}
			_, err := f.Start(f.ctx, r)
			if errors.Is(err, ErrLocked) {
				rejected.Add(1)
			}
		})
	}
	wg.Wait()
	close(release)
	must(t, <-done)
	check(t, rejected.Load() == 20 && len(f.d.Changes) == 2, rejected.Load(), f.d.Changes)
	f.restart()
	f.d.OnChange = nil
	v, err := f.Detail(f.ctx, owner, 1)
	must(t, err)
	check(t, v.Phase == "review" && v.Effective && v.Count == 1 && v.Serial == 1 && len(f.sent("dm")) == 0 && len(f.sent("snapshot")) == 2, v)
	_, err = f.Revoke(f.ctx, owner, 44, nil)
	check(t, errors.Is(err, ErrLocked), err)
	_, err = f.Pending(f.ctx, trusted)
	check(t, errors.Is(err, community.ErrDenied), err)
	a, err := f.Pending(f.ctx, owner)
	must(t, err)
	check(t, len(a) == 1, a)
	_, err = f.Resolve(f.ctx, trusted, a[0], true, "审计")
	check(t, errors.Is(err, community.ErrDenied), err)
	_, err = f.Resolve(f.ctx, owner, a[0], true, " ")
	check(t, errors.Is(err, community.ErrInvalid), err)
	f.sql("CREATE TRIGGER stop BEFORE INSERT ON case_audit BEGIN SELECT RAISE(FAIL,'test'); END")
	_, err = f.Resolve(f.ctx, owner, a[0], true, "审计")
	check(t, err != nil && f.count("SELECT count(*) FROM target_locks") == 1, err)
	f.sql("DROP TRIGGER stop")
	var ok atomic.Int64
	for range 8 {
		wg.Go(func() {
			if _, err := f.Resolve(f.ctx, owner, a[0], true, "审计记录"); err == nil {
				ok.Add(1)
			}
		})
	}
	wg.Wait()
	check(t, ok.Load() == 1 && len(f.sent("dm")) == 1 && len(f.sent("public")) == 1 && len(f.sent("vote")) == 1 && len(f.d.Changes) == 2, ok.Load(), f.d.Sent)
	v, err = f.Detail(f.ctx, owner, 1)
	must(t, err)
	check(t, v.Phase == "active" && v.Serial == 1 && v.Count == 1, v)
	check(t, f.count("SELECT count(*) FROM case_audit") == 1, "audit")
}
func TestMultipleUncertainAndDurability(t *testing.T) {
	for _, apply := range []bool{true, false} {
		f := setup(t)
		f.d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
		v := f.start(req("first", 44))
		check(t, !v.Effective && v.Phase == "review" && v.Count == 0, v)
		v, err := f.Resolve(f.ctx, owner, v.Actions[0], apply, "核实第一项")
		must(t, err)
		check(t, v.Effective == apply && v.Phase == "review" && len(f.sent("dm")) == 0, v)
		f.restart()
		v, err = f.Resolve(f.ctx, owner, v.Actions[1], false, "核实第二项")
		must(t, err)
		check(t, v.Effective == apply && v.Phase != "review" && (len(f.sent("dm")) == 1) == apply, v)
	}
	f := setup(t)
	f.sql("CREATE TRIGGER stop BEFORE UPDATE OF state ON role_actions WHEN NEW.state='intent' BEGIN SELECT RAISE(FAIL,'test'); END")
	_, err := f.Start(f.ctx, req("fail", 44))
	check(t, err != nil && len(f.d.Changes) == 0, err)
	f.sql("DROP TRIGGER stop")
	f.restart()
	check(t, f.count("SELECT count(*) FROM role_actions WHERE state='interrupted'") == 2, "planned recovery")
	f.sql("CREATE TRIGGER stop BEFORE UPDATE OF state ON role_actions WHEN NEW.state='done' BEGIN SELECT RAISE(FAIL,'test'); END")
	v, err := f.Start(f.ctx, req("lost", 44))
	// A failed writeback stops further role changes. The unfinished request
	// needs review immediately. A later unattempted role is interrupted.
	check(t, err != nil && v.Phase == "review" && len(f.d.Changes) == 1 && !v.Effective, v, err)
	check(t, v.Actions[0].State == "unknown" && v.Actions[1].State == "interrupted", v.Actions)
}
func TestReversalExceptionsAndRetry(t *testing.T) {
	f := setup(t)
	v := f.start(req("a", 44))
	cross := Principal{Guild: 6, User: 2}
	_, err := f.Revoke(f.ctx, cross, 44, nil)
	check(t, errors.Is(err, community.ErrDenied), err)
	f.d.Members[sim.Pair{Guild: 1, User: 44}] = community.Member{Present: true, Roles: []ID{11}}
	f.d.OnChange = func(a community.Change) community.Outcome { return community.Failed }
	v, err = f.Revoke(f.ctx, trusted, 44, nil)
	must(t, err)
	check(t, v.Phase == "partial" && v.Effective && v.Count == 1 && len(f.d.Changes) == 3, v)
	_, err = f.Revoke(f.ctx, trusted, 44, map[int64]string{v.Actions[1].ID: "退出"})
	check(t, errors.Is(err, community.ErrDenied), err)
	v, err = f.Revoke(f.ctx, owner, 44, map[int64]string{v.Actions[1].ID: "模拟越权例外"})
	must(t, err)
	check(t, v.Phase == "partial" && len(f.d.Changes) == 4 && v.Actions[3].Attempt == 2, v)
	f.d.MissingRoles[sim.Pair{Guild: 6, User: 61}] = true
	cross.User = owner.User
	v, err = f.Revoke(f.ctx, cross, 44, map[int64]string{v.Actions[1].ID: "原身份组已删除"})
	must(t, err)
	check(t, v.Phase == "revoked" && !v.Effective && v.Count == 0 && v.Serial == 1 && v.Actions[3].State == "exempt", v)
	_, err = f.Revoke(f.ctx, owner, 44, nil)
	check(t, errors.Is(err, ErrNothing), err)
	f.d.OnChange = nil
	v = f.start(req("b", 44))
	check(t, v.Serial == 2 && v.Count == 1, v)
	f.d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
	v, err = f.Revoke(f.ctx, trusted, 44, nil)
	must(t, err)
	check(t, v.Phase == "review" && v.Count == 1, v)
	f.restart()
	a, err := f.Pending(f.ctx, owner)
	must(t, err)
	check(t, len(a) == 1, a)
	n := len(f.d.Changes)
	v, err = f.Resolve(f.ctx, owner, a[0], true, "审计恢复")
	must(t, err)
	check(t, v.Phase == "revoked" && v.Count == 0 && len(f.sent("dm")) == 2 && len(f.d.Changes) == n, v)
}
func TestLatestMissingBasis(t *testing.T) {
	f := setup(t)
	f.start(req("a", 44))
	f.sql(`INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,created_ms,updated_ms,source) VALUES('44','2','1','0','0','legacy','','','[]','active',1,9999999999999,9999999999999,'legacy')`)
	_, err := f.Revoke(f.ctx, owner, 44, nil)
	check(t, errors.Is(err, ErrBasis) && len(f.d.Changes) == 2, err)
	_, err = f.Detail(f.ctx, owner, 12345)
	check(t, errors.Is(err, sql.ErrNoRows), err)
}

func TestWeightedSettlementAndBookingNotification(t *testing.T) {
	f := setup(t)
	for i := range 3 {
		f.target(44)
		f.start(req(fmt.Sprint(i), 44))
	}
	f.target(44)
	f.d.OnSend = func(d community.Delivery) community.Receipt {
		if d.Kind == "appointment" {
			return community.Receipt{Outcome: community.Unknown}
		}
		return good(d)
	}
	a := appt("five", 44)
	a.Weight = 2
	b := f.start(a)
	check(t, b.Phase == "waiting" && b.Count == 3, b)
	f.restart()
	f.now = f.now.Add(2 * time.Minute)
	work, err := f.Claim(f.ctx, f.now)
	must(t, err)
	must(t, work(f.ctx))
	r, err := f.Detail(f.ctx, trusted, b.ID)
	must(t, err)
	check(t, r.Count == 5 && r.Serial == 4 && r.Weight == 2 && len(f.sent("dm")) == 4 && len(f.sent("public")) == 4 && len(f.d.Changes) == 8, r)
	v, err := f.Revoke(f.ctx, trusted, 44, nil)
	must(t, err)
	check(t, v.Count == 3 && v.Serial == 4 && len(f.sent("appointment")) == 1, v)
}

func TestLongDirectStopsAtUncertainPart(t *testing.T) {
	for _, outcome := range []community.Outcome{community.Failed, community.Unknown} {
		f := setup(t)
		body := strings.Repeat("文💡", 1300)
		_, err := f.DB.Exec(`UPDATE notice_settings SET document=json_set(document,'$.Essays[0].Body',?)`, body)
		must(t, err)
		f.d.OnSend = func(d community.Delivery) community.Receipt {
			if d.Kind == "dm_0002" {
				return community.Receipt{Outcome: outcome}
			}
			return good(d)
		}
		v := f.start(req("long", 44))
		check(t, len(v.Notice.Parts) > 2 && len(f.sent("dm")) == 1 && len(f.sent("dm_0002")) == 1 && len(f.sent("dm_0003")) == 0 && len(f.sent("public")) == 1 && v.Effective, v.DMProgress())
		f.restart()
		must(t, f.ResumePending(f.ctx))
		check(t, len(f.sent("dm")) == 1 && len(f.sent("dm_0002")) == 1 && len(f.sent("dm_0003")) == 0, "replayed")
	}
}
