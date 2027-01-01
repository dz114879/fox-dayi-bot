// Package rehearsal runs a self-contained local scenario. It owns a temporary
// database and has no facility for loading the production configuration.
package rehearsal

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/jobs"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/schedule"
	"fox-dayi-bot/internal/sim"
)

type ID = community.ID
type session struct {
	ctx    context.Context
	w      io.Writer
	at     time.Time
	path   string
	cfg    *config.Config
	d      *sim.Discord
	store  *catalog.Store
	mod    *moderation.Engine
	bc     *broadcast.Engine
	alerts int
}

var admin = community.Principal{Guild: 10, User: 1, Name: "模拟管理员"}
var helper = community.Principal{Guild: 10, User: 2, Name: "模拟答疑员", Roles: []ID{3}}

func (s *session) open() error {
	var err error
	if s.store != nil {
		if err = s.store.Close(); err != nil {
			return err
		}
	}
	if s.store, err = catalog.Open(s.ctx, s.path); err != nil {
		return err
	}
	if err := sim.SeedNotices(s.ctx, s.store.DB()); err != nil {
		return err
	}
	runtime, err := jobs.Open(s.ctx, s.store.DB(), s.cfg, s.d, func() time.Time { return s.at }, func(string, int64) { s.alerts++ })
	if err != nil {
		return err
	}
	s.mod = runtime.Moderation
	s.bc = runtime.Broadcast
	return s.mod.ResumePending(s.ctx)
}
func (s *session) claim(src schedule.Source) error {
	task, err := src.Claim(s.ctx, s.at)
	if err != nil {
		return err
	}
	if task == nil {
		return errors.New("预期任务未到期")
	}
	return task(s.ctx)
}
func (s *session) request(nonce string, u ID, delay string) moderation.Request {
	mode := moderation.Appointment
	if delay == "" {
		mode = moderation.Normal
	}
	return moderation.Request{Nonce: nonce, Actor: helper, ReasonKey: "third", Mode: mode, Delay: delay, ConfirmedBy: helper.User, Source: community.Message{Guild: 10, Channel: 100, ID: 800 + u, Author: u, Name: "模拟成员"}}
}
func (s *session) sent(kind string) int {
	n := 0
	for _, m := range s.d.Sent {
		if m.Kind == kind {
			n++
		}
	}
	return n
}
func (s *session) rules() error {
	plan, err := s.store.Preview(s.ctx, []byte(`[{"host":"example.org","name":"示例","verdict":"bad"},{"host":"https://api.example.org:443/v1","name":"特例","verdict":"good"}]`))
	if err != nil {
		return err
	}
	if err = s.store.Apply(s.ctx, catalog.Actor{User: "1", Guild: "10"}, plan); err != nil {
		return err
	}
	hit, err := s.store.Lookup(s.ctx, "sub.api.example.org")
	if err != nil || hit.Host != "api.example.org" || hit.Verdict != "good" {
		return errors.New("规则优先级异常")
	}
	fmt.Fprintln(s.w, "1/6  名单查询　子域名命中 api.example.org 的合规规则。")
	return nil
}
func (s *session) broadcast() error {
	for _, id := range []ID{100, 101} {
		if err := s.bc.Allow(s.ctx, admin, id, true); err != nil {
			return err
		}
	}
	once, err := s.bc.Create(s.ctx, helper, broadcast.Spec{Body: "模拟定点提醒", Targets: []ID{100}, At: s.at.Add(2 * time.Minute)})
	if err != nil {
		return err
	}
	loop, err := s.bc.Create(s.ctx, helper, broadcast.Spec{Body: "模拟循环提醒", Targets: []ID{100, 101}, Period: 10 * time.Minute, First: true})
	if err != nil {
		return err
	}
	if _, err = s.bc.NowOnce(s.ctx, helper, loop.ID, loop.Revision); err != nil {
		return err
	}
	s.at = s.at.Add(2 * time.Minute)
	if err = s.claim(s.bc); err != nil {
		return err
	}
	status, err := s.bc.Get(s.ctx, helper, once.ID)
	if err != nil || status.Status != "ended" || s.sent("broadcast") != 5 {
		return errors.New("定点任务状态异常")
	}
	s.at = s.at.Add(29 * time.Minute)
	if err = s.open(); err != nil {
		return err
	}
	next, err := s.bc.Next(s.ctx)
	if err != nil || !next.Equal(s.at.Add(9*time.Minute)) || s.sent("broadcast") != 5 {
		return errors.New("周期漂移或重启补发")
	}
	if err = s.bc.Allow(s.ctx, admin, 101, false); err != nil {
		return err
	}
	s.at = next
	if err = s.claim(s.bc); !errors.Is(err, community.ErrDenied) {
		return errors.New("目标权限未复核")
	}
	state, err := s.bc.Get(s.ctx, admin, loop.ID)
	if err != nil || state.Status != "paused" || s.sent("broadcast") != 5 {
		return errors.New("应暂停整条广播")
	}
	fmt.Fprintln(s.w, "2/6  广播　　　定点执行一次，循环跳过停机期间的 3 轮。移出一个白名单目标后整条暂停。")
	return nil
}
func (s *session) penalty() error {
	s.d.OnChange = func(c community.Change) community.Outcome {
		if c.Guild == 20 {
			return community.Unknown
		}
		return community.Done
	}
	r, err := s.mod.Start(s.ctx, s.request("normal", 44, ""))
	if err != nil {
		return err
	}
	if r.Phase != "review" || r.Count != 1 || s.sent("dm") != 0 || s.sent("vote") != 0 {
		return errors.New("核实前结算异常")
	}
	if _, err = s.mod.Start(s.ctx, s.request("busy", 44, "2m")); !errors.Is(err, moderation.ErrLocked) {
		return errors.New("目标占用丢失")
	}
	if err = s.open(); err != nil {
		return err
	}
	pending, err := s.mod.Pending(s.ctx, admin)
	if err != nil || len(pending) != 1 {
		return errors.New("重启后核实明细异常")
	}
	r, err = s.mod.Resolve(s.ctx, admin, pending[0], false, "模拟审计已核对，第二服未执行")
	if err != nil {
		return err
	}
	if r.Count != 1 || r.Serial != 1 || s.sent("dm") != 1 || s.sent("public") != 1 || len(s.d.Changes) != 2 {
		return errors.New("重复执行或重复计次")
	}
	fmt.Fprintln(s.w, "3/6  联动处罚　一服成功，另一服响应丢失。重启后由 Owner 核实，共计一次，通知各一次。")
	v, err := s.mod.VoteStatus(s.ctx, helper, r.ID)
	if err != nil {
		return err
	}
	if _, err = s.mod.Cast(s.ctx, helper, r.ID, v.Channel, v.Panel, true); err != nil {
		return err
	}
	if err = s.open(); err != nil {
		return err
	}
	v, err = s.mod.Cast(s.ctx, admin, r.ID, v.Channel, v.Panel, true)
	if err != nil || v.State != "deleted" || s.sent("delete_original") != 1 || s.sent("clear_snapshot") != 0 {
		return errors.New("投票终局异常")
	}
	s.d.OnChange = nil
	r, err = s.mod.Revoke(s.ctx, helper, 44, nil)
	if err != nil || r.Phase != "revoked" || r.Count != 0 || r.Serial != 1 || len(s.d.Changes) != 3 {
		return errors.New("撤销结算异常")
	}
	fmt.Fprintln(s.w, "4/6  投票撤销　两票跨重启生效，删除模拟原文并保留快照。撤销后有效次数归零，原序号保留。")
	return nil
}
func (s *session) appointments() error {
	ok, err := s.mod.Start(s.ctx, s.request("kept", 45, "2m"))
	if err != nil {
		return err
	}
	canceled, err := s.mod.Start(s.ctx, s.request("cancel", 46, "1m"))
	if err != nil {
		return err
	}
	missed, err := s.mod.Start(s.ctx, s.request("past", 47, "1m"))
	if err != nil {
		return err
	}
	if _, err = s.mod.Cancel(s.ctx, helper, canceled.ID); err != nil {
		return err
	}
	g := s.cfg.Guilds[10]
	g.Group = ""
	g.Remove = []ID{11, 12}
	s.cfg.Guilds[10] = g
	s.at = s.at.Add(90 * time.Second)
	if err = s.open(); err != nil {
		return err
	}
	count := len(s.d.Changes)
	s.at = s.at.Add(30 * time.Second)
	if err = s.claim(s.mod); err != nil {
		return err
	}
	for id, want := range map[int64]string{ok.ID: "active", canceled.ID: "canceled", missed.ID: "expired"} {
		actual, err := s.mod.Detail(s.ctx, admin, id)
		if err != nil || actual.Phase != want {
			return errors.New("预约终态不符")
		}
	}
	if len(s.d.Changes) != count+1 || s.d.Changes[count].Role != 11 || s.d.Changes[count].User != 45 || s.sent("clear_snapshot") != 1 {
		return errors.New("预约范围扩大或清理错误")
	}
	fmt.Fprintln(s.w, "5/6  预约　　　一条取消，一条停机过期，一条到期只处理原范围和新配置都包含的身份组。")
	return nil
}
func verify(ctx context.Context, db *sql.DB) error {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM target_locks)+(SELECT count(*) FROM deliveries WHERE state IN ('queued','intent'))+(SELECT count(*) FROM pragma_foreign_key_check)`).Scan(&n); err != nil {
		return err
	}
	if n != 0 {
		return errors.New("仍有意外占用或未结投递")
	}
	return nil
}
func Run(ctx context.Context, w io.Writer) error {
	root, err := os.MkdirTemp("", "fox-rehearsal-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	at, err := broadcast.Beijing("2026-12-22 23:55")
	if err != nil {
		return err
	}
	cfg := &config.Config{Owner: 1, Guilds: map[ID]config.Guild{10: {Group: "demo", Roles: []ID{3}, Remove: []ID{11}, Logs: []ID{102}, Vote: 103}, 20: {Group: "demo", Remove: []ID{21}}}}
	s := &session{ctx: ctx, w: w, path: filepath.Join(root, "demo.sqlite"), cfg: cfg, d: sim.New(), at: at}
	for _, ch := range []ID{100, 101, 102, 103} {
		s.d.Channels[ch] = community.Channel{Guild: 10, ID: ch}
	}
	s.d.Members[sim.Pair{Guild: 10, User: 2}] = community.Member{Present: true, Name: helper.Name, Roles: helper.Roles}
	for _, u := range []ID{44, 45, 46, 47} {
		s.d.Members[sim.Pair{Guild: 10, User: u}] = community.Member{Present: true, Roles: []ID{11, 12}}
		s.d.Members[sim.Pair{Guild: 20, User: u}] = community.Member{Present: true, Roles: []ID{21}}
	}
	defer func() {
		if s.store != nil {
			s.store.Close()
		}
	}()
	fmt.Fprintln(w, "青丘 2.1.0 · 离线演练　使用模拟 Discord、可控时钟和临时数据库")
	for _, step := range []func() error{s.open, s.rules, s.broadcast, s.penalty, s.appointments} {
		if err = step(); err != nil {
			return err
		}
	}
	if err = s.resilience(); err != nil {
		return err
	}
	if err = verify(ctx, s.store.DB()); err != nil {
		return err
	}
	fmt.Fprintf(w, "6/6  对账通过　目标占用和未结投递均为 0。模拟告警 %d 条，临时数据将在退出时清理。\n", s.alerts)
	return nil
}
