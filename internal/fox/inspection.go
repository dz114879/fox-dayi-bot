package fox

import (
	"context"
	"fmt"
	"strings"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/view"
)

func outcomeText(state community.Outcome) string {
	switch state {
	case community.Done:
		return "已完成"
	case community.Failed:
		return "失败"
	case community.Unknown:
		return "结果待核对"
	case community.Queued:
		return "尚未投递"
	case community.Skipped:
		return "已跳过"
	case "intent":
		return "等待回执"
	}
	return "未记录"
}

func kindText(kind string) string {
	if part, ok := community.DMPart(kind); ok && part > 1 {
		return fmt.Sprintf("成员私信 · 第 %d 段", part)
	}
	names := map[string]string{
		"appointment": "预约公告", "snapshot": "原生快照", "card": "管理卡片", "dm": "成员私信", "public": "原频道公告", "vote": "投票面板", "edit_vote": "投票结果更新",
		"clear_card": "清理卡片", "clear_snapshot": "清理快照", "delete_original": "删除原消息"}
	if label := names[kind]; label != "" {
		return label
	}
	if strings.HasPrefix(kind, "reverse_") {
		return "撤销日志"
	}
	if suffix, ok := strings.CutPrefix(kind, "edit_card_"); ok {
		return "更新卡片 · " + moderation.PhaseText(suffix)
	}
	if suffix, ok := strings.CutPrefix(kind, "receipt_"); ok {
		return "预约回执 · " + moderation.PhaseText(suffix)
	}
	return "其他投递"
}

func channelLink(guild, channel, message community.ID) string {
	if guild == 0 || channel == 0 || message == 0 {
		return ""
	}
	location := community.Message{Guild: guild, Channel: channel, ID: message}
	return "\n" + location.Link()
}

func deliveryLine(c moderation.Case, d community.Result, links bool) string {
	label := kindText(d.Kind) + " · " + outcomeText(d.Outcome)
	if d.Detail != "" {
		label += " · " + view.Text(d.Detail, 160)
	}
	if part, ok := community.DMPart(d.Kind); ok && part > 1 {
		return label
	}
	switch d.Kind {
	case "dm":
		return label + " · 接收人 " + caseUser(c, d.Target)
	case "delete_original":
		return label + " · 原消息 #" + d.Target.String()
	}
	if strings.HasPrefix(d.Kind, "receipt_") {
		return label + " · 创建者 " + caseUser(c, d.Target)
	}
	label += " · 频道 " + channelRef(d.Target)
	if links && !strings.HasPrefix(d.Kind, "clear_") {
		guild := c.ManagementGuild
		if d.Kind == "public" || d.Kind == "appointment" {
			guild = c.Source.Guild
		}
		label += channelLink(guild, d.Target, d.Remote)
	}
	return label
}

func reviewLabel(a moderation.Action) string {
	op := "移除"
	if a.Op == "restore" {
		op = "恢复"
	}
	return fmt.Sprintf("操作 #%d · %s · 第 %d 次尝试", a.ID, op, a.Attempt)
}

func actionLabel(state string) string {
	if known := map[string]string{"planned": "计划中", "intent": "等待确认", "done": "已完成", "failed": "失败", "unknown": "待核实", "interrupted": "中断未执行", "exempt": "已豁免", "held": "已持有"}[state]; known != "" {
		return known
	}
	return moderation.PhaseText(state)
}

func (a *App) caseDetail(ctx context.Context, who caller, p community.Principal, id int64, back draft) reply {
	admin := who.tier == config.Owner
	info, err := a.jobs.mod.Inspect(ctx, p, id)
	if err != nil {
		return workflowError(err)
	}
	if len(info.Notice.Labels) == 0 && len(info.Results)+len(info.Actions) > 0 {
		info.Notice.Labels = a.jobs.mod.DisplayNames(ctx, info.Source.Guild)
	}
	blocks := []view.Block{{Body: caseLine(info.Case)}}
	add := func(section, body string) { blocks = append(blocks, view.Block{Section: section, Body: body}) }
	if view.Units(info.Reason) > 300 {
		add("完整原因", view.Text(info.Reason, 1200))
	}
	for _, g := range info.Results {
		op := "移除"
		if g.Op == "restore" {
			op = "恢复"
		}
		add("分服结果", fmt.Sprintf("%s · %s · %s", info.GuildLabel(g.Guild), op, info.ResultLabel(g)))
	}
	for _, x := range info.Actions {
		op := "移除项"
		if x.Op == "restore" {
			op = "恢复项"
		}
		line := fmt.Sprintf("%s · %s · %s · %s\n%s", op, info.GuildLabel(x.Guild), info.RoleLabel(x.Role), actionLabel(x.State), dayTime(x.ChangedMS))
		if admin && x.Attempt > 0 {
			line += fmt.Sprintf(" · 第 %d 次尝试", x.Attempt)
		}
		if admin && x.Detail != "" {
			line += " · " + view.Text(x.Detail, 300)
		}
		add("身份组处理", line+fmt.Sprintf(" · 技术明细：操作 #%d", x.ID))
	}
	if line := info.DMProgress(); line != "" {
		add("通知", line)
	}
	for _, d := range info.Deliveries {
		add("留证和通知", deliveryLine(info.Case, d, true))
	}
	if info.Vote != nil {
		v := info.Vote
		add("投票", v.Description()+channelLink(v.Guild, v.Channel, v.Panel))
	}
	if info.Serial > 0 {
		add("技术明细", fmt.Sprintf("原始处罚序号 %d", info.Serial))
	}
	if admin {
		for _, x := range info.Audit {
			action := map[string]string{"resolve": "结果核实", "cancel": "取消预约", "reverse": "发起撤销", "exempt": "豁免恢复"}[x.Action]
			if x.ActionID != 0 {
				action += fmt.Sprintf(" · 操作 #%d", x.ActionID)
			}
			add("操作审计", fmt.Sprintf("%s · %s · 操作者 <@%d>\n%s → %s\n%s", dayTime(x.AtMS), action, x.Actor, actionLabel(x.Before), actionLabel(x.After), view.Text(x.Reason, 1400)))
		}
	}
	if back.kind == "bookings" && (info.Source.Guild != p.Guild || info.Phase != "waiting") {
		return plain("预约状态已变化，请刷新预约列表。")
	}
	cancel := int64(0)
	if back.kind == "bookings" && info.Case.CanCancel(p, a.cfg) {
		cancel = info.Case.ID
	}
	return a.detailPage(who, back, fmt.Sprintf("记录详情 · 当前有效 %d 次", info.Count), view.Pages(blocks), 0, cancel)
}

func cursor(raw string) (int64, bool) {
	if raw == "" {
		return 0, true
	}
	return number(strings.TrimSpace(raw))
}
func (a *App) issues(ctx context.Context, who caller, p community.Principal, raw string) reply {
	before, ok := cursor(raw)
	if !ok {
		return plain("请填写有效的记录编号。")
	}
	list, more, err := a.jobs.mod.Issues(ctx, p, before)
	if err != nil {
		return workflowError(err)
	}
	var blocks []view.Block
	for _, v := range list {
		text := fmt.Sprintf("记录 #%d · %s\n待发 %d · 待核对 %d · 失败 %d", v.ID, moderation.PhaseText(v.Phase), v.Pending, v.Unknown, v.Failed)
		if v.VoteUnknown {
			text += " · 删帖结果待核对"
		}
		if v.Residual {
			text += " · 留证残留"
		}
		if v.MissingPanel {
			text += " · 投票待关联"
		}
		blocks = append(blocks, view.Block{Body: text})
	}
	if more {
		blocks = append(blocks, view.Block{Body: fmt.Sprintf("继续查看时将「早于」填为 %d。", list[len(list)-1].ID)})
	}
	return a.privatePages(who, "异常和待办 · 用 /快速处罚 详情 查看记录", blocks)
}

func (a *App) broadcastRecords(ctx context.Context, who caller, p community.Principal, id int64, raw string) reply {
	before, ok := cursor(raw)
	if !ok {
		return plain("请填写有效的投递轮次编号。")
	}
	list, more, err := a.jobs.bc.Records(ctx, p, id, before)
	if err != nil {
		return workflowError(err)
	}
	var blocks []view.Block
	for _, v := range list {
		kind := map[string]string{"scheduled": "计划", "manual": "手动", "first": "首发"}[v.Kind]
		section := fmt.Sprintf("轮次 #%d · %s · %s", v.Run, kind, dayTime(v.TickMS))
		text := map[string]string{"done": "投递完成", "issues": "投递异常", "interrupted": "本轮中断", "paused": "失权或目标失效，已暂停", "skipped": "未发送目标已跳过", "claimed": "已领取", "sending": "正在发送"}[v.Status]
		if v.Target != 0 {
			text += fmt.Sprintf(" · 频道 %d · %s", v.Target, outcomeText(v.Outcome))
			if v.Recalled {
				text += " · 消息已撤回"
			} else if v.Remote != 0 && v.Outcome == community.Done {
				text += fmt.Sprintf("\n<https://discord.com/channels/%d/%d/%d>", p.Guild, v.Target, v.Remote)
			}
		}
		blocks = append(blocks, view.Block{Section: section, Body: text})
	}
	if more {
		blocks = append(blocks, view.Block{Body: fmt.Sprintf("继续查看时将「早于」填为 %d。", list[len(list)-1].Run)})
	}
	return a.privatePages(who, fmt.Sprintf("广播 #%d · 逐轮投递", id), blocks)
}
