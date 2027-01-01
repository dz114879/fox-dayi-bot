package fox

import (
	"context"
	"fmt"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/view"
	"github.com/disgoorg/disgo/discord"
	"strings"
)

func person(name string, id community.ID) string {
	if id == 0 {
		return "未记录"
	}
	label := fmt.Sprintf("<@%d>", id)
	if name != "" {
		label += "（" + view.Text(name, 48) + "）"
	}
	return label
}
func channelRef(id community.ID) string {
	if id == 0 {
		return "未记录"
	}
	return fmt.Sprintf("<#%d>", id)
}

func caseUser(c moderation.Case, id community.ID) string {
	name := ""
	switch id {
	case c.Source.Author:
		name = c.Source.Name
	case c.Actor:
		name = c.ActorName
	}
	return person(name, id)
}
func roleLabels(c moderation.Case, ids []community.ID) string {
	var labels []string
	for _, id := range ids {
		labels = append(labels, c.RoleLabel(id))
	}
	if len(labels) == 0 {
		return "无"
	}
	return strings.Join(labels, "、")
}
func reasonLabel(c moderation.Case) string {
	if c.Reason == "" {
		return "未记录"
	}
	return view.Text(c.Reason, 500)
}
func (a *App) records(ctx context.Context, who caller, p community.Principal, d draft) reply {
	const width = 3
	var list []moderation.Case
	var body strings.Builder
	var total int
	if d.kind == "bookings" {
		rows, err := a.jobs.mod.Appointments(ctx, p)
		if err != nil {
			return workflowError(err)
		}
		for _, r := range rows {
			if d.filter == 0 || r.Actor == p.User {
				list = append(list, r)
			}
		}
		total = len(list)
		d.page = min(d.page, max(0, total-1)/width)
		list = list[d.page*width : min(total, (d.page+1)*width)]
	} else {
		filter := []string{"active", "scheduled", "all"}[d.filter]
		h, err := a.jobs.mod.Timeline(ctx, p, d.user, filter, d.page*width, width)
		if err != nil {
			return workflowError(err)
		}
		list, total = h.Cases, h.Total
		fmt.Fprintf(&body, "<@%d> · 有效处罚 %d 次 · 处罚记录 %d 条 · 已撤销 %d 条\n", d.user, h.Effective, h.Active+h.Revoked, h.Revoked)
		if c := h.Waiting; c != nil {
			fmt.Fprintf(&body, "**等待预约 #%d** · <@%d> · <t:%d:F>\n", c.ID, c.Actor, c.DueMS/1000)
		}
	}
	d.selections = nil
	d.last = max(0, total-1) / width
	for _, c := range list {
		d.selections = append(d.selections, c.ID)
		if d.kind == "bookings" {
			fmt.Fprintf(&body, "\n**记录 #%d · %s · 计划计 %d 次**\n目标 %s · 预约人 %s · <t:%d:F>\n", c.ID, reasonLabel(c), c.Weight, caseUser(c, c.Source.Author), caseUser(c, c.Actor), c.DueMS/1000)
		} else {
			fmt.Fprintf(&body, "\n**#%d · %s · 计 %d 次** · %s · 执行者 %s · **%s**", c.ID, reasonLabel(c), c.Weight, dayTime(c.CreatedMS), person(c.ActorName, c.Actor), moderation.PhaseText(c.Phase))
			if c.Phase == "revoked" && c.Revoker != 0 {
				fmt.Fprintf(&body, " · 撤销人 <@%d> · %s", c.Revoker, dayTime(c.UpdatedMS))
			}
			body.WriteString("\n")
		}
		body.WriteString(c.OriginalMessage() + "\n")
	}
	if len(list) == 0 {
		body.WriteString("\n暂无记录。")
	}
	id := a.panels.add(who, panel{kind: casesPanel, draft: &d}, a.now())
	if id == "" {
		return plain(busy)
	}
	var filters, buttons []discord.ActionRowSubComponent
	for i, name := range d.filters {
		filters = append(filters, discord.NewSecondaryButton(name, buttonID(id, "filter", i)).WithDisabled(i == d.filter))
	}
	filters = append(filters, discord.NewPrimaryButton("刷新", buttonID(id, "reload", d.page)))
	rows := []discord.LayoutComponent{discord.NewActionRow(filters...)}
	for i, n := range d.selections {
		buttons = append(buttons, discord.NewSecondaryButton(fmt.Sprintf("详情 #%d", n), buttonID(id, "record", i)))
	}
	if len(buttons) > 0 {
		rows = append(rows, discord.NewActionRow(buttons...))
	}
	nav := append(pageButtons(id, "history", d.page, d.last+1), discord.NewSecondaryButton("关闭", buttonID(id, "close", 0)))
	rows = append(rows, discord.NewActionRow(nav...))
	return card(fmt.Sprintf("%s · 共 %d 条记录 · 第 %d 页", d.filters[d.filter], total, d.page+1), body.String(), rows...)
}

// A detail or receipt panel owns its optional cancel action for the whole
// page lifecycle, so closing or leaving the panel releases the capacity.
func (a *App) detailPage(who caller, d draft, title string, pages []string, index int, cancel int64) reply {
	id := a.panels.add(who, panel{kind: recordPanel, draft: &d, title: title, pages: pages, ownerOnly: who.tier == config.Owner, cancel: cancel}, a.now())
	if id == "" {
		return plain(busy)
	}
	var nav []discord.ActionRowSubComponent
	if len(pages) > 1 {
		nav = pageButtons(id, "detailPage", index, len(pages))
	}
	if d.kind != "" {
		label := "返回历史"
		if d.kind == "bookings" {
			label = "返回列表"
		}
		nav = append(nav, discord.NewPrimaryButton(label, buttonID(id, "returnList", 0)))
	}
	if cancel != 0 {
		nav = append(nav, discord.NewDangerButton("取消预约", buttonID(id, "cancelOne", 0)))
	}
	nav = append(nav, discord.NewSecondaryButton("关闭", buttonID(id, "close", 0)))
	return card(title, pages[index], discord.NewActionRow(nav...))
}
