package fox

import (
	"context"
	"fmt"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/view"
	"github.com/disgoorg/disgo/discord"
)

func dayTime(ms int64) string {
	if ms <= 0 {
		return "未记录"
	}
	return time.UnixMilli(ms).In(ops.Beijing).Format("2006-01-02 15:04")
}
func originalMessage(c moderation.Case) string {
	s := c.Source
	if c.Origin == "legacy.sync" && s.ID != 0 {
		return fmt.Sprintf("原消息 · 未记录 · 同步消息 ID %d", s.ID)
	}
	if s.Guild != 0 && s.Channel != 0 && s.ID != 0 {
		return "<" + s.Link() + ">"
	}
	if link, ok := parseLink(c.LegacyMessageLink); ok &&
		(s.Guild == 0 || s.Guild == link.guild) && (s.Channel == 0 || s.Channel == link.channel) && (s.ID == 0 || s.ID == link.message) {
		location := community.Message{Guild: link.guild, Channel: link.channel, ID: link.message}
		return "原消息 · <" + location.Link() + ">"
	}
	return "原消息 · 未记录"
}

func caseLine(c moderation.Case) string {
	serial := "未记录"
	if c.Serial > 0 {
		serial = fmt.Sprintf("%d", c.Serial)
	}
	reason := view.Text(c.Reason, 300)
	if reason == "" {
		reason = "未记录"
	}
	origin := map[string]string{"local": "本地", "legacy.local": "旧版本地", "legacy.sync": "历史同步"}[c.Origin]
	if origin == "" {
		origin = "来源未记录"
	}
	mode := map[moderation.Mode]string{moderation.Normal: "普通", moderation.Remote: "远距", moderation.Appointment: "预约", "legacy": "旧版"}[c.Mode]
	if mode != "" {
		origin += " · " + mode
	}
	if c.Source.Guild > 0 {
		origin += fmt.Sprintf(" · 服务器 %d", c.Source.Guild)
	} else {
		origin += " · 来源服未记录"
	}
	text := fmt.Sprintf("**记录 #%d · %s**　%s\n目标 %s　执行者 %s\n%s · 原序号 %s", c.ID, moderation.PhaseText(c.Phase), dayTime(c.CreatedMS), nameID(c.Source.Name, c.Source.Author), nameID(c.ActorName, c.Actor), origin, serial)
	if c.DueMS > 0 {
		text += "\n预约时间 " + dayTime(c.DueMS)
	}
	return text + fmt.Sprintf("\n计作 · %d 次\n", c.Weight) + originalMessage(c) + "\n原因 " + reason
}
func (a *App) receipt(who caller, r moderation.Report, problem error) reply {
	blocks := []view.Block{{Body: caseLine(r.Case)}}
	if len(r.Management(a.cfg).Logs) == 0 {
		warning := "留证异常：未找到管理日志目标，无法发送管理卡片和原生快照，请人工留证。"
		if r.Reversal > 0 {
			warning = "未找到管理日志目标，无法发送撤销日志，请人工留证。"
		}
		blocks = append(blocks, view.Block{Body: warning})
	}
	for _, g := range r.Results {
		blocks = append(blocks, view.Block{Body: fmt.Sprintf("服务器 %d · %s · %s", g.Guild, g.Op, view.Text(g.Summary, 600))})
	}
	if line := r.DMProgress(); line != "" {
		blocks = append(blocks, view.Block{Body: line})
	}
	for _, d := range r.Deliveries {
		if d.Outcome != community.Skipped && (d.Outcome != community.Done || d.Kind == "snapshot" || d.Kind == "card" || d.Kind == "public" || d.Kind == "appointment") {
			blocks = append(blocks, view.Block{Body: deliveryLine(r.Case, d, false)})
		}
	}
	if problem != nil {
		blocks = append(blocks, view.Block{Body: workflowError(problem).text})
	}
	return a.privatePages(who, fmt.Sprintf("执行回执 · 有效 %d 次", r.Count), blocks)
}
func (a *App) history(ctx context.Context, who caller, p community.Principal, u community.ID, page int) reply {
	const width = 2
	history, err := a.jobs.mod.History(ctx, p, u, page*width, width)
	if err != nil {
		return workflowError(err)
	}
	if len(history.Cases) == 0 {
		return plain("该用户暂无更多历史记录。")
	}
	var parts []string
	for _, c := range history.Cases {
		r, err := a.jobs.mod.Detail(ctx, p, c.ID)
		if err != nil {
			return workflowError(err)
		}
		var results []string
		exempt := false
		for _, a := range r.Actions {
			if a.State == "exempt" {
				exempt = true
			}
		}
		if exempt && c.Phase == "revoked" {
			results = append(results, "已撤销，部分身份组未恢复")
		}
		for _, g := range r.Results {
			kind := "移除"
			if g.Op == "restore" {
				kind = "恢复"
			}
			results = append(results, fmt.Sprintf("%d · %s · %s", g.Guild, kind, view.Text(g.Summary, 300)))
		}
		if len(results) == 0 {
			results = append(results, "分服明细 · 未记录")
		}
		parts = append(parts, view.Clip(caseLine(c), 620)+"\n"+view.Clip(strings.Join(results, "\n"), 270))
	}
	res := plain(fmt.Sprintf("**全服历史 · 共 %d 条记录 · 当前有效 %d 次 · 第 %d 页**\n\n%s", history.Total, history.Effective, page+1, strings.Join(parts, "\n\n")))
	last := (page+1)*width >= history.Total
	if page == 0 && last {
		return res
	}
	id := a.panels.add(who, panel{kind: casesPanel, draft: &draft{user: u}}, a.now())
	if id == "" {
		return plain(busy)
	}
	res.rows = []discord.LayoutComponent{discord.NewActionRow(
		discord.NewSecondaryButton("上一页", buttonID(id, "history", max(0, page-1))).WithDisabled(page == 0),
		discord.NewSecondaryButton("下一页", buttonID(id, "history", page+1)).WithDisabled(last),
		discord.NewSecondaryButton("关闭", buttonID(id, "close", 0)))}
	return res
}
func (a *App) workflowSlash(ctx context.Context, who caller, p community.Principal, d discord.SlashCommandInteractionData) reply {
	op := *d.SubCommandName
	if d.CommandName() == "定时广播" {
		return a.broadcastSlash(ctx, who, p, d)
	}
	m := a.jobs.mod
	n, valid := number(d.String("编号"))
	switch op {
	case "详情":
		if !valid {
			return plain("请填写有效的处罚记录编号。")
		}
		return a.caseDetail(ctx, who, p, n)
	case "异常":
		if d.CommandName() != "处罚核实" || who.tier != config.Owner {
			return plain(denied)
		}
		return a.issues(ctx, who, p, d.String("早于"))
	case "历史":
		u := d.User("用户").ID
		if raw := d.String("用户id"); raw != "" {
			if u != 0 {
				return plain("请选择用户或填写用户 ID，二选一。")
			}
			u, _ = config.ID(strings.TrimSpace(raw))
		}
		if u == 0 {
			return plain("请选择用户或填写有效的用户 ID。")
		}
		return a.history(ctx, who, p, u, 0)
	case "预约列表":
		list, err := m.Appointments(ctx, p)
		if err != nil {
			return workflowError(err)
		}
		var blocks []view.Block
		for _, c := range list {
			blocks = append(blocks, view.Block{Body: caseLine(c)})
		}
		return a.privatePages(who, "待执行预约 · 北京时间", blocks)
	case "取消预约":
		if !valid {
			return plain("请填写有效预约编号。")
		}
		return a.cancelOne(ctx, who, p, n)
	case "取消我的预约":
		list, err := m.Appointments(ctx, p)
		if err != nil {
			return workflowError(err)
		}
		var selection []int64
		for _, c := range list {
			if c.Actor == p.User {
				selection = append(selection, c.ID)
			}
		}
		count := len(selection)
		if op == "取消我的预约" && count > 0 {
			return a.ask(who, draft{kind: "cancelAll", selections: selection}, fmt.Sprintf("取消自己当前待执行的 %d 条预约，并清理相应预约卡片和快照。", count))
		}
		return plain("找不到可取消的预约。")
	case "撤销", "例外撤销":
		user, err := config.ID(strings.TrimSpace(d.String("目标")))
		if err != nil {
			return plain("请填写有效用户 ID。")
		}
		if op == "例外撤销" && who.tier != config.Owner {
			return plain(denied)
		}
		if c, err := m.Occupied(ctx, p, user); err != nil {
			return workflowError(err)
		} else if c.ID != 0 {
			return a.conflict(who, p, c)
		}
		r, err := m.Latest(ctx, p, user)
		if err != nil {
			return workflowError(err)
		}
		item := draft{kind: "revoke", id: r.ID, user: user}
		text := caseLine(r.Case) + fmt.Sprintf("\n完整撤销将减少 %d 次\n本次实际移除明细", r.Weight)
		count := 0
		for _, a := range r.Actions {
			if a.Op == "remove" && a.State == "done" {
				count++
				text += fmt.Sprintf("\n移除项 %d · 服 %d · 身份组 %d", a.ID, a.Guild, a.Role)
			}
		}
		if count == 0 {
			return workflowError(moderation.ErrBasis)
		}
		if op == "例外撤销" {
			target, ok := number(d.String("移除项"))
			why := strings.TrimSpace(d.String("依据"))
			if !ok || why == "" {
				return plain("需要原始移除项编号和依据。")
			}
			item.exemptions = map[int64]string{target: why}
			text += fmt.Sprintf("\n申请核对第 %d 项豁免，依据 %s", target, view.Text(why, 200))
		}
		return a.ask(who, item, text)
	case "待核实":
		if who.tier != config.Owner {
			return plain(denied)
		}
		items, err := m.Pending(ctx, p)
		if err != nil {
			return workflowError(err)
		}
		var blocks []view.Block
		for _, a := range items {
			r, err := m.Detail(ctx, p, a.CaseID)
			if err != nil {
				return workflowError(err)
			}
			text := fmt.Sprintf("**%s**　%s\n处罚 #%d · 目标 %d · 服 %d · 身份组 %d", reviewLabel(a), dayTime(a.ChangedMS), r.ID, r.Source.Author, a.Guild, a.Role)
			for _, g := range r.Results {
				text += fmt.Sprintf("\n%d · %s", g.Guild, view.Text(g.Summary, 200))
			}
			blocks = append(blocks, view.Block{Body: text})
		}
		return a.privatePages(who, "Owner 待核实项", blocks)
	case "确认":
		if who.tier != config.Owner {
			return plain(denied)
		}
		why := strings.TrimSpace(d.String("依据"))
		choice := d.String("结果")
		if !valid || why == "" || choice != "已生效" && choice != "未生效" {
			return plain("需要有效操作编号、结论和核实依据。")
		}
		items, err := m.Pending(ctx, p)
		if err != nil {
			return workflowError(err)
		}
		for _, a0 := range items {
			if a0.ID == n {
				d := draft{kind: "resolve", review: a0, why: why, approval: choice == "已生效"}
				return a.ask(who, d, fmt.Sprintf("记录 #%d · %s · 服 %d · 身份组 %d\n结论 %s · 依据 %s", a0.CaseID, reviewLabel(a0), a0.Guild, a0.Role, choice, view.Text(why, 500)))
			}
		}
		return plain("该操作已结算或记录缺失。")
	}
	return plain(expired)
}
func (a *App) workflowButton(ctx context.Context, who caller, p community.Principal, act action) reply {
	d := *act.panel.draft
	if !a.panels.consume(act.id) {
		return plain(expired)
	}
	switch act.operation {
	case "cancelOne":
		return a.cancelOne(ctx, who, p, d.id)
	case "history":
		return a.history(ctx, who, p, d.user, act.page)
	case "confirm":
		if d.kind == "discardDraft" {
			return a.deleteDraft(ctx, who, d.id)
		}
		if d.kind == "punish" {
			if !a.verifyMessage(ctx, p, &d) {
				return plain("源消息读取权限或作者已变化，请重新选择。")
			}
			return a.perform(ctx, who, p, d)
		}
		if (d.kind == "resolve" || len(d.exemptions) > 0 || d.kind == "allow") && who.tier != config.Owner {
			return plain(denied)
		}
		if !a.jobs.enabled(d.kind) {
			return a.jobs.stop("已确认操作流程。")
		}
		m := a.jobs.mod
		switch d.kind {
		case "cancel", "cancelAll":
			var reports []moderation.Report
			var err error
			if d.kind == "cancel" {
				reports, err = m.Cancel(ctx, p, d.id)
			} else {
				reports, err = m.CancelMineIfSame(ctx, p, d.selections)
			}
			if err != nil && len(reports) == 0 {
				return workflowError(err)
			}
			var blocks []view.Block
			for _, r := range reports {
				title := fmt.Sprintf("预约 #%d · 已取消", r.ID)
				blocks = append(blocks, view.Block{Body: title})
				for _, del := range r.Deliveries {
					var body string
					switch {
					case (del.Kind == "card" || del.Kind == "snapshot") && del.Outcome == community.Unknown && del.Remote == 0:
						body = fmt.Sprintf("%s · 频道 %d · 投递结果未知，可能残留，请人工核对", kindText(del.Kind), del.Target)
					case strings.HasPrefix(del.Kind, "clear_") && del.Outcome != community.Done:
						body = fmt.Sprintf("%s · 频道 %d · 待清理", kindText(del.Kind), del.Target)
						if who.tier == config.Owner {
							for _, src := range r.Deliveries {
								if src.Kind == strings.TrimPrefix(del.Kind, "clear_") && src.Target == del.Target {
									body += channelLink(r.ManagementGuild, src.Target, src.Remote)
								}
							}
						}
					default:
						continue
					}
					blocks = append(blocks, view.Block{Section: fmt.Sprintf("预约 #%d · 清理明细", r.ID), Body: body})
				}
			}
			if err != nil {
				blocks = append(blocks, view.Block{Body: "部分清理结果待核对，请查看记录详情。"})
			}
			return a.privatePages(who, "预约取消结果", blocks)
		case "revoke", "resolve":
			var r moderation.Report
			var err error
			if d.kind == "revoke" {
				r, err = m.RevokeIfLatest(ctx, p, d.user, d.id, d.exemptions)
			} else {
				r, err = m.Resolve(ctx, p, d.review, d.approval, d.why)
			}
			if r.ID == 0 && err != nil {
				return workflowError(err)
			}
			return a.receipt(who, r, err)
		case "allow", "recallJob", "cancelJob", "deleteJob":
			return a.confirmBroadcast(ctx, who, p, d)
		}
	default:
		return a.broadcastButton(ctx, who, p, act)
	}
	return plain(expired)
}
