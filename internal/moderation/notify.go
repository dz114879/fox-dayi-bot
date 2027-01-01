package moderation

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/templates"
)

func stamp(ms int64) string {
	return time.UnixMilli(ms).In(time.FixedZone("CST", 8*3600)).Format("2006-01-02 15:04:05 +08:00")
}
func (r Report) Description() string {
	var b strings.Builder
	fmt.Fprintf(&b, "记录 #%d · %s · %s\n目标 %s (%d) · 执行者 %s (%d)\n%s · %s\n%s\n原始序号 %d · 当前有效 %d 次", r.ID, r.Mode, PhaseText(r.Phase), r.Source.Name, r.Source.Author, r.ActorName, r.Actor, r.Reason, stamp(r.CreatedMS), r.Source.Link(), r.Serial, r.Count)
	if r.DueMS != 0 {
		fmt.Fprintf(&b, "\n预约执行 %s", stamp(r.DueMS))
	}
	if r.Revoker != 0 {
		fmt.Fprintf(&b, "\n撤销操作人 %d", r.Revoker)
	}
	for _, g := range r.Results {
		fmt.Fprintf(&b, "\n服务器 %d · %s · %s", g.Guild, g.Op, g.Summary)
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

func (r Report) noticeFields() templates.Fields {
	var impact []string
	for _, a := range r.Actions {
		if a.Op == "remove" && a.State == "done" {
			impact = append(impact, fmt.Sprintf("%d / %d", a.Guild, a.Role))
		}
	}
	return templates.Fields{Target: fmt.Sprintf("%s (%d)", r.Source.Name, r.Source.Author), Actor: fmt.Sprintf("%s (%d)", r.ActorName, r.Actor), Time: stamp(r.UpdatedMS), Reason: r.Reason, Impact: strings.Join(impact, "\n")}
}

// Report only delivery status to the creator. Remote message IDs, links to
// management channels and internal diagnostics remain restricted to the owner.
func (r Report) receiptText() string {
	var b strings.Builder
	b.WriteString(r.Description())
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
	d := community.Delivery{Kind: k, CaseID: r.ID, Source: r.Source, Guild: r.Source.Guild}
	if _, ok := e.Config.Guilds[d.Guild]; !ok {
		return d, "原服务器已移出授权范围", nil
	}
	if k == "dm" || k == "public" || k == "vote" {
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
	case k == "dm":
		if to != r.Source.Author {
			return d, "目标成员已变化", nil
		}
		d.User = to
		text, err := e.Templates.Render(r.ReasonKey, r.noticeFields())
		if err != nil {
			return d, "私信模板渲染失败", nil
		}
		d.Text = text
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
		f := r.noticeFields()
		d.Channel, d.Title = to, "社区管理通知"
		d.Text = fmt.Sprintf("目标 %s\n执行者 %s\n原因 %s", f.Target, f.Actor, r.Reason)
		if extra := e.Templates.Explanation(r.ReasonKey); extra != "" {
			d.Text += "\n" + extra
		}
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
	d.Text, d.Title = r.Description(), "管理记录"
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
