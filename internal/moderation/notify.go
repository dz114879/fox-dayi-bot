package moderation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/storage"
)

func reportMention(id ID) string {
	if id == 0 {
		return "未记录"
	}
	return fmt.Sprintf("<@%d>", id)
}

// OriginalMessage is display-only. A historic URL never supplies authority
// to act on a guild or message missing from the recorded source.
func (c Case) OriginalMessage() string {
	s := c.Source
	if c.Origin == "legacy.sync" {
		return "原消息 · 未记录（历史同步）"
	}
	if s.Guild != 0 && s.Channel != 0 && s.ID != 0 {
		return s.Link()
	}
	if link, ok := community.ParseMessageLink(c.LegacyMessageLink); ok &&
		(s.Guild == 0 || s.Guild == link.Guild) && (s.Channel == 0 || s.Channel == link.Channel) && (s.ID == 0 || s.ID == link.ID) {
		return link.Link()
	}
	return "原消息 · 未记录"
}

func (c Case) ModeLabel() string {
	mode := map[Mode]string{Normal: "普通", Remote: "远距", Appointment: "预约", "legacy": "旧版"}[c.Mode]
	if mode == "" {
		mode = "未记录"
	}
	return mode
}

func (r Report) Description() string {
	var b strings.Builder
	reason := r.Reason
	if strings.TrimSpace(reason) == "" {
		reason = "未记录"
	}
	essay := r.Notice.Name
	if strings.TrimSpace(essay) == "" {
		essay = "未记录"
	}
	created := "未记录"
	if r.CreatedMS > 0 {
		created = fmt.Sprintf("<t:%d:F>", r.CreatedMS/1000)
	}
	fmt.Fprintf(&b, "记录 #%d · %s · %s\n目标 %s · 执行者 %s\n原因：%s\n小作文：%s · 计作 %d 次 · 当前有效 %d 次\n创建 %s\n%s", r.ID, r.ModeLabel(), PhaseText(r.Phase), reportMention(r.Source.Author), reportMention(r.Actor), reason, essay, r.Weight, r.Count, created, r.OriginalMessage())
	if r.DueMS > 0 {
		fmt.Fprintf(&b, "\n预约执行 <t:%d:F>", r.DueMS/1000)
	}
	if r.Revoker != 0 {
		fmt.Fprintf(&b, "\n撤销操作人 <@%d>", r.Revoker)
	}
	for _, g := range r.Results {
		fmt.Fprintf(&b, "\n%s · %s · %s", r.GuildLabel(g.Guild), map[string]string{"remove": "移除", "restore": "恢复"}[g.Op], r.ResultLabel(g))
	}
	return b.String()
}

func PhaseText(phase string) string {
	label := map[string]string{"preparing": "留证中", "waiting": "等待执行", "executing": "执行中", "review": "结果待核实", "active": "有效", "canceled": "已取消", "expired": "已过期", "failed": "失败", "reversing": "撤销中", "partial": "部分恢复", "revoked": "已撤销"}[phase]
	if label == "" {
		return phase
	}
	return label
}

// Keep detailed diagnostics in the permission-checked inspection panel.
func (r Report) receiptText() string {
	var b strings.Builder
	b.WriteString(r.Description() + "\n" + r.DMProgress())
	for _, item := range r.Deliveries {
		if item.Outcome != community.Failed && item.Outcome != community.Unknown {
			continue
		}
		var label string
		switch item.Kind {
		case "dm":
			label = "成员私信"
		case "public":
			label = "原频道公告"
		case "vote":
			label = "投票面板"
		case "snapshot":
			label = "原生快照"
		case "card":
			label = "管理卡片"
		default:
			phase, ok := strings.CutPrefix(item.Kind, "edit_card_")
			if !ok {
				continue
			}
			label = "更新卡片（" + PhaseText(phase) + "）"
		}
		if item.Kind != "dm" && item.Kind != "public" {
			label += " · 频道 " + item.Target.String()
		}
		status := "失败"
		if item.Outcome == community.Unknown {
			status = "结果未知，待核对"
		}
		fmt.Fprintf(&b, "\n%s · %s", label, status)
	}
	return b.String()
}

func (e *Engine) destination(ctx context.Context, guild, ch ID) bool {
	d, err := e.Platform.Channel(ctx, ch)
	return err == nil && !d.Missing && d.ID == ch && d.Guild == guild
}

// Build the payload at the point of delivery. Never route an old record to a
// newly configured channel or send a success notice for an already reversed case.
func (e *Engine) payload(ctx context.Context, r Report, item community.Result) (community.Delivery, string, error) {
	k, to := item.Kind, item.Target
	part, dm := community.DMPart(k)
	d := community.Delivery{Kind: k, CaseID: r.ID, Source: r.Source, Guild: r.Source.Guild}
	if _, ok := e.Config.Guilds[d.Guild]; !ok {
		return d, "原服务器已移出授权范围", nil
	}
	if dm || k == "public" || k == "vote" {
		if r.Phase != "active" || !r.Effective {
			return d, "处罚状态已变化", storage.ErrChanged
		}
	}
	switch {
	case k == "appointment":
		if r.Phase != "waiting" || r.DueMS <= e.Now().UnixMilli() || to != r.Source.Channel {
			return d, "预约已变化", storage.ErrChanged
		}
		d.Channel, d.Title, d.Footer = to, "预约答题处罚通知", fmt.Sprintf("预约编号：#%d", r.ID)
		d.Text = fmt.Sprintf("<@%d> 因 %s 被 <@%d> 要求重新答题。\n处罚将在 <t:%d:F> 执行。", r.Source.Author, strings.Join(strings.Fields(r.Reason), " "), r.Actor, r.DueMS/1000)
		return d, "", nil
	case dm:
		if to != r.Source.Author {
			return d, "目标成员已变化", nil
		}
		d.User = to
		if part > len(r.Notice.Parts) {
			return d, "缺少已受理的私信内容", nil
		}
		if part > 1 {
			priorKind, ok := community.DMPartKind(part - 1)
			if !ok {
				return d, "缺少已受理的私信内容", nil
			}
			prior, err := e.journal().Record(ctx, scope(r.ID), priorKind, to)
			if err != nil {
				return d, "", err
			}
			if prior.Outcome == community.Queued {
				return d, "", community.ErrUnavailable
			}
			if prior.Outcome != community.Done {
				return d, "前段未确认，已停止后续私信", storage.ErrChanged
			}
		}
		d.Text = r.Notice.Parts[part-1]
		return d, "", nil
	case strings.HasPrefix(k, "receipt_"):
		// Earlier deliveries in this batch have now written their outcomes.
		current, err := e.report(ctx, r.ID)
		if err != nil {
			return d, "", err
		}
		if k != "receipt_"+current.Phase || to != current.Actor {
			return d, "预约状态已变化", storage.ErrChanged
		}
		if _, err := community.Current(ctx, e.Config, e.Platform, d.Guild, current.Actor); err != nil {
			return d, "创建者资格复核失败", nil
		}
		d.User, d.Text = to, current.receiptText()
		return d, "", nil
	case k == "public":
		if to != r.Source.Channel {
			return d, "原频道已变化", nil
		}
		d.Channel = to
		booking := int64(0)
		if r.Mode == Appointment {
			booking = r.ID
		}
		d.Text = r.Notice.Announcement(r.Source.Author.String(), r.Actor.String(), r.Weight, r.Count, booking)
		return d, "", nil
	}

	// Only management messages cross guilds. Keep the original source on the
	// delivery for native forwards and for links back to the reported message.
	g := r.Management(e.Config)
	d.Guild = r.ManagementGuild
	if k == "vote" || k == "edit_vote" {
		if to != g.Vote || !e.destination(ctx, d.Guild, to) {
			return d, "投票频道已变更或无法访问", nil
		}
		d.Channel = to
		if k == "vote" {
			d.Title = "删除原消息投票"
			d.Text = fmt.Sprintf("记录 #%d · %s\n两名不同成员同意即删除，一票拒绝即否决。", r.ID, r.Source.Link())
		} else {
			v, err := getVote(ctx, e.DB, r.ID)
			if err != nil {
				return d, "", err
			}
			if v.Guild != d.Guild || v.Channel != to || v.State == "pending" || v.State == "deleting" {
				return d, "投票状态已变化", storage.ErrChanged
			}
			d.Title, d.Text, d.Message = "删除投票已结束", v.Description(), v.Panel
		}
		return d, "", nil
	}
	if !slices.Contains(g.Logs, to) || !e.destination(ctx, d.Guild, to) {
		return d, "管理频道已变更或无法访问", nil
	}
	d.Channel = to
	switch {
	case k == "snapshot" || k == "card":
		if r.Mode == Appointment && r.Phase != "preparing" {
			return d, "预约留证已经结束", storage.ErrChanged
		}
		if k == "snapshot" {
			return d, "", nil
		}
	case strings.HasPrefix(k, "edit_card_"):
		if k != "edit_card_"+r.Phase {
			return d, "卡片已有更新状态", storage.ErrChanged
		}
		// The confirmed receipt is authoritative even if linking it to the
		// evidence row was interrupted. Never edit an unconfirmed message.
		card, err := e.journal().Record(ctx, scope(r.ID), "card", to)
		if err != nil {
			return d, "", err
		}
		if card.Outcome != community.Done || card.Remote == 0 {
			return d, "原卡片未确认", storage.ErrChanged
		}
		d.Message = card.Remote
	case k == "clear_card" || k == "clear_snapshot":
		var card, snap ID
		if err := e.DB.QueryRowContext(ctx, "SELECT card,snapshot FROM evidence WHERE case_id=? AND channel=?", r.ID, to.String()).Scan(&card, &snap); err != nil {
			return d, "", err
		}
		d.Message = card
		if k == "clear_snapshot" {
			d.Message = snap
		}
		if r.Phase != "canceled" || d.Message == 0 || d.Message == r.Source.ID {
			return d, "清理对象无效", nil
		}
		return d, "", nil
	case strings.HasPrefix(k, "reverse_"):
		if k != fmt.Sprintf("reverse_%d_%s", r.Reversal, r.Phase) {
			return d, "撤销状态已变化", storage.ErrChanged
		}
		d.Title, d.Text = "撤销记录", r.Description()
		return d, "", nil
	default:
		return d, "未识别的投递类型", nil
	}
	d.Text, d.Title = r.Description(), fmt.Sprintf("答题处罚 · #%d", r.ID)
	if r.Mode == Appointment && (r.Phase == "preparing" || r.Phase == "waiting") {
		d.Title = fmt.Sprintf("预约送走 · #%d", r.ID)
	}
	snap, err := e.journal().Record(ctx, scope(r.ID), "snapshot", to)
	if err != nil && err != sql.ErrNoRows {
		return d, "", err
	}
	if snap.Outcome == community.Done && snap.Remote != 0 {
		d.Text += fmt.Sprintf("\n快照 https://discord.com/channels/%d/%d/%d", d.Guild, to, snap.Remote)
	} else {
		d.Text += "\n原生快照未确认"
	}
	return d, "", nil
}

func (r Report) ResultLabel(g GuildResult) string {
	var details []string
	for _, a := range r.Actions {
		if a.Guild == g.Guild && a.Op == g.Op {
			details = append(details, r.RoleLabel(a.Role)+" "+actionStatus(a))
		}
	}
	if len(details) > 0 {
		return strings.Join(details, "，")
	}
	return g.Summary
}
