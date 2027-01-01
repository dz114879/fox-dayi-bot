package fox

import (
	"context"
	"fmt"
	"github.com/disgoorg/disgo/discord"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/view"
)

func dayTime(ms int64) string {
	if ms <= 0 {
		return "未记录"
	}
	return time.UnixMilli(ms).In(ops.Beijing).Format("2006-01-02 15:04")
}
func originalMessage(c moderation.Case) string {
	s := c.Source
	if c.Origin == "legacy.sync" {
		return "原消息 · 未记录（历史同步）"
	}
	if s.Guild != 0 && s.Channel != 0 && s.ID != 0 {
		return s.Link()
	}
	if link, ok := parseLink(c.LegacyMessageLink); ok &&
		(s.Guild == 0 || s.Guild == link.guild) && (s.Channel == 0 || s.Channel == link.channel) && (s.ID == 0 || s.ID == link.message) {
		location := community.Message{Guild: link.guild, Channel: link.channel, ID: link.message}
		return location.Link()
	}
	return "原消息 · 未记录"
}

func caseLine(c moderation.Case) string {
	mode := map[moderation.Mode]string{moderation.Normal: "普通", moderation.Remote: "远距", moderation.Appointment: "预约", "legacy": "旧版"}[c.Mode]
	body := fmt.Sprintf("**记录 #%d · %s · %s**\n目标 %s · 执行者 %s\n原因 %s · 计作 %d 次\n时间 %s", c.ID, mode, moderation.PhaseText(c.Phase), person(c.Source.Name, c.Source.Author), person(c.ActorName, c.Actor), reasonLabel(c), c.Weight, dayTime(c.CreatedMS))
	if c.Notice.Name != "" {
		body += " · 小作文 " + view.Text(c.Notice.Name, 80)
	}
	if c.DueMS > 0 {
		body += fmt.Sprintf("\n预约时间 <t:%d:F>", c.DueMS/1000)
	}
	if c.Source.Guild == 0 {
		body += "\n来源服未记录"
	}
	return body + "\n" + originalMessage(c)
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
		blocks = append(blocks, view.Block{Body: fmt.Sprintf("%s · %s · %s", r.GuildLabel(g.Guild), map[string]string{"remove": "移除", "restore": "恢复"}[g.Op], r.ResultLabel(g))})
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
func (a *App) workflowSlash(ctx context.Context, who caller, p community.Principal, d discord.SlashCommandInteractionData) reply {
	op := *d.SubCommandName
	if d.CommandName() == "定时广播" {
		return a.broadcastSlash(ctx, who, p, d)
	}
	m := a.jobs.mod
	n, valid := number(d.String("编号"))
	switch op {
	case "配置":
		return a.settingsHome(ctx, who)
	case "详情":
		if !valid {
			return plain("请填写有效的处罚记录编号。")
		}
		return a.caseDetail(ctx, who, p, n, draft{})
	case "异常":
		if d.CommandName() != "处罚核实" || who.tier != config.Owner {
			return plain(denied)
		}
		return a.issues(ctx, who, p, d.String("早于"))
	case "查询":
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
		return a.records(ctx, who, p, draft{kind: "profile", user: u, filters: []string{"处罚历史", "预约记录", "全部记录"}})
	case "预约列表":
		return a.records(ctx, who, p, draft{kind: "bookings", filters: []string{"全部预约", "我的预约"}})
	case "取消预约":
		if !valid {
			return plain("请填写有效预约编号。")
		}
		return a.cancelOne(ctx, who, p, n)
	case "取消我的预约":
		list, err := m.Mine(ctx, p)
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
				text += fmt.Sprintf("\n移除项 %d · %s · %s", a.ID, r.GuildLabel(a.Guild), r.RoleLabel(a.Role))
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
	case "cfg":
		return a.settingAction(ctx, who, p, act)
	case "cancelOne":
		return a.cancelOne(ctx, who, p, d.id)
	case "history", "filter", "returnList", "reload":
		if act.operation == "filter" {
			d.filter, d.page = act.page, 0
		} else if act.operation == "history" {
			d.page = act.page
		}
		return a.records(ctx, who, p, d)
	case "record":
		return a.caseDetail(ctx, who, p, d.selections[act.page], d)
	case "detailPage":
		return a.detailPage(who, d, act.panel.title, act.panel.pages, act.page)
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
