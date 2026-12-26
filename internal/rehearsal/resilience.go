package rehearsal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
	"fox-dayi-bot/internal/storage"
)

// All faults are injected into the demo's temporary connection. Reopening
// it drops the TEMP triggers and exercises the same recovery path as startup.
func (s *session) resilience() error {
	g := s.cfg.Guilds[10]
	g.Group = "demo"
	g.Logs = []ID{102, 104}
	s.cfg.Guilds[10] = g
	s.d.Channels[104] = community.Channel{ID: 104, Guild: 10}
	for _, user := range []ID{51, 52, 53, 54, 55} {
		for _, guild := range []ID{10, 20} {
			s.d.Members[sim.Pair{Guild: guild, User: user}] = community.Member{Present: true, Roles: []ID{guild + 1}}
		}
	}
	if db, err := catalog.Open(s.ctx, s.path); !errors.Is(err, storage.ErrInUse) {
		if db != nil {
			db.Close()
		}
		return errors.New("重复实例进入数据库")
	}
	fmt.Fprintln(s.w, "  故障复核 1/6　同一数据库的第二个写入实例被拦截。")
	changes, sends := len(s.d.Changes), len(s.d.Sent)
	if _, err := s.store.DB().ExecContext(s.ctx, `CREATE TEMP TRIGGER demo_stop BEFORE UPDATE OF state ON deliveries
 WHEN NEW.state='intent' BEGIN SELECT RAISE(FAIL,'simulated interruption'); END`); err != nil {
		return err
	}
	r, err := s.mod.Start(s.ctx, s.request("commit", 51, ""))
	if err == nil || !r.Effective || len(r.Deliveries) != 7 || len(s.d.Sent) != sends {
		return errors.New("结算待办未完整保存")
	}
	if err = s.open(); err != nil {
		return err
	}
	if err = s.open(); err != nil {
		return err
	}
	r, err = s.mod.Detail(s.ctx, admin, r.ID)
	if err != nil || r.Count != 1 || len(s.d.Sent)-sends != 7 || len(s.d.Changes)-changes != 2 {
		return errors.New("中断恢复出现漏投或重复操作")
	}
	for _, d := range r.Deliveries {
		if d.Outcome != community.Done {
			return errors.New("待办未完成")
		}
	}
	fmt.Fprintln(s.w, "  故障复核 2/6　两服处理后模拟中断，连续重启两次，7 项待办各完成一次。")
	return s.moreFaults()
}

func (s *session) moreFaults() error {
	ctx, cancel := context.WithCancel(s.ctx)
	s.d.OnChange = func(community.Change) community.Outcome { cancel(); return community.Done }
	before := len(s.d.Changes)
	r, err := s.mod.Start(ctx, s.request("uncertain", 52, ""))
	cancel()
	s.d.OnChange = nil
	if err == nil || r.Phase != "review" {
		return errors.New("身份组写回中断后未进入核实")
	}
	pending, err := s.mod.Pending(s.ctx, admin)
	if err != nil || len(pending) != 1 || pending[0].CaseID != r.ID {
		return errors.New("核实列表缺少中断项")
	}
	if err = s.mod.ResumePending(s.ctx); err != nil {
		return err
	}
	r, err = s.mod.Resolve(s.ctx, admin, pending[0], true, "模拟审计确认")
	if err != nil || r.Count != 1 || len(s.d.Changes) != before+1 {
		return errors.New("中断核实重复修改身份组")
	}
	fmt.Fprintln(s.w, "  故障复核 3/6　请求超时后直接核实，尚未开始的身份组操作保留中断标记。")
	panels := s.sent("vote")
	if _, err = s.store.DB().ExecContext(s.ctx, `CREATE TEMP TRIGGER demo_vote BEFORE INSERT ON votes BEGIN SELECT RAISE(ABORT,'simulated write failure'); END`); err != nil {
		return err
	}
	r, err = s.mod.Start(s.ctx, s.request("panel", 53, ""))
	if err == nil || s.sent("vote") != panels+1 {
		return errors.New("投票故障注入失败")
	}
	if err = s.open(); err != nil {
		return err
	}
	v, err := s.mod.VoteStatus(s.ctx, helper, r.ID)
	if err != nil || v.Panel == 0 || v.State != "pending" || s.sent("vote") != panels+1 {
		return errors.New("原投票面板未恢复")
	}
	fmt.Fprintln(s.w, "  故障复核 4/6　投票写入失败后重新关联原面板。")
	r, err = s.mod.Start(s.ctx, s.request("cards", 54, "1m"))
	if err != nil || r.Phase != "waiting" {
		return errors.New("预约创建异常")
	}
	matched := 0
	for _, d := range s.d.Sent {
		if d.CaseID == r.ID && d.Kind == "edit_card_waiting" && strings.Contains(d.Text, "等待执行") {
			matched++
		}
	}
	if matched != 2 {
		return errors.New("等待状态未写到两个频道")
	}
	s.at = s.at.Add(2 * time.Minute)
	before = len(s.d.Changes)
	if err = s.open(); err != nil {
		return err
	}
	matched = 0
	for _, d := range s.d.Sent {
		if d.CaseID == r.ID && d.Kind == "edit_card_expired" && strings.Contains(d.Text, "已过期") {
			matched++
		}
	}
	if matched != 2 || len(s.d.Changes) != before {
		return errors.New("过期预约处理异常")
	}
	fmt.Fprintln(s.w, "  故障复核 5/6　两个预约卡片均更新至等待与过期状态，身份组保持原样。")
	delete(s.d.Channels, 104)
	r, err = s.mod.Start(s.ctx, s.request("logs", 55, ""))
	if err != nil {
		return err
	}
	matched = 0
	for _, d := range r.Deliveries {
		if d.Target == 104 && d.Outcome == community.Failed && d.Detail != "" {
			matched++
		}
	}
	issues, _, err := s.mod.Issues(s.ctx, admin, 0)
	if err != nil || len(issues) == 0 || issues[0].ID != r.ID || matched != 2 || !r.Effective {
		return errors.New("留证异常无法追踪")
	}
	fmt.Fprintln(s.w, "  故障复核 6/6　失效频道的卡片和快照均有失败明细，可从异常列表定位。")
	return nil
}
