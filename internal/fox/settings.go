package fox

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/internal/view"
	"fox-dayi-bot/templates"
)

// Only actions actually offered by this panel can be resolved. Item indices
// are valid solely within the displayed revision; no recipient comes from UI.
type settingButton struct {
	label, op string
	index     int
	modal     bool
}
type settings struct {
	revision            int64
	section             string
	index               int
	name, body, binding string
	buttons             []settingButton
	pages               []string
	next                *templates.Set
	change              moderation.NoticeChange
	sample              templates.Snapshot
}

func (s *settings) add(label, op string, i int) {
	s.buttons = append(s.buttons, settingButton{label, op, i, false})
}
func (s *settings) edit(label, op string, i int) {
	s.buttons = append(s.buttons, settingButton{label, op, i, true})
}
func (a *App) settingsCard(who caller, s settings, title, text string) reply {
	id := a.panels.add(who, panel{kind: settingsPanel, draft: &draft{settings: &s}}, a.now())
	if id == "" {
		return plain(busy)
	}
	var rows []discord.LayoutComponent
	var buttons []discord.ActionRowSubComponent
	for i, b := range s.buttons {
		btn := discord.NewSecondaryButton(view.Clip(b.label, 80), buttonID(id, "cfg", i))
		if b.op == "save" {
			btn = discord.NewSuccessButton(b.label, buttonID(id, "cfg", i))
		}
		buttons = append(buttons, btn)
		if len(buttons) == 5 || i == len(s.buttons)-1 {
			rows = append(rows, discord.NewActionRow(buttons...))
			buttons = nil
		}
	}
	return card(title, text, rows...)
}

const staleNotice = "配置已变化或不可用，请重新打开 /快速处罚 配置。"

func (a *App) settingsHome(ctx context.Context, who caller) reply {
	c, err := templates.Load(ctx, a.jobs.mod.DB)
	if err != nil {
		return plain("配置不可用，请先离线完成文案初始化。")
	}
	s := settings{revision: c.Revision}
	var lines []string
	count := 0
	for _, e := range c.Essays {
		if !e.Disabled {
			count++
		}
	}
	for _, r := range c.Reasons {
		if !r.Disabled {
			lines = append(lines, view.Text(r.Name, 75)+" → "+view.Text(c.Essays[c.EssayIndex(r.Essay)].Name, 75))
		}
	}
	s.add("私信小作文", "essay", 0)
	s.add("处罚原因", "reason", 0)
	s.add("通用私信设置", "common", 0)
	s.add("公开说明", "public", 0)
	s.add("模拟预览", "preview", 0)
	text := fmt.Sprintf("全服共享 · 已启用 %d 篇小作文、%d 个原因（含自定义）\n默认原因：%s\n\n%s", count, len(lines), view.Text(c.Reasons[c.ReasonIndex(c.Default)].Name, 80), strings.Join(lines, "\n"))
	if !a.jobs.writes.Moderation {
		text = "仅预览，不能保存或发送测试。\n" + text
	}
	return a.settingsCard(who, s, "快速处罚 · 配置中心", view.Clip(text, 4096))
}
func (a *App) settingList(who caller, c templates.Set, section string, start int) reply {
	s := settings{revision: c.Revision, section: section}
	n := len(c.Reasons)
	title := "处罚原因"
	if section == "essay" {
		n = len(c.Essays)
		title = "私信小作文"
	}
	if section == "public" {
		title = "公开说明"
		s.edit("通用公开说明", "public", 0)
	}
	var lines []string
	for i := start; i < min(start+5, n); i++ {
		var name string
		var off bool
		if section == "essay" {
			name, off = c.Essays[i].Name, c.Essays[i].Disabled
		} else {
			name, off = c.Reasons[i].Name, c.Reasons[i].Disabled
		}
		if off {
			name = "[已停用] " + name
		}
		lines = append(lines, fmt.Sprintf("%d. %s", i+1, view.Text(name, 100)))
		if section == "public" {
			s.edit(name, "specific", i)
		} else {
			s.add(name, "item", i)
		}
	}
	if section != "public" {
		s.edit("新增"+title, section, -1)
	}
	if start > 0 {
		s.add("上一页", section, start-5)
	}
	if start+5 < n {
		s.add("下一页", section, start+5)
	}
	s.add("返回配置", "home", 0)
	return a.settingsCard(who, s, title+" · 全服共享", strings.Join(lines, "\n"))
}
func associations(c templates.Set, id string) string {
	var names []string
	for _, r := range c.Reasons {
		if r.Essay == id && !r.Disabled {
			names = append(names, view.Text(r.Name, 80))
		}
	}
	if len(names) == 0 {
		return "无"
	}
	return strings.Join(names, "、")
}
func (a *App) settingItem(who caller, c templates.Set, s settings, i int) reply {
	s.index = i
	s.buttons = nil
	var name, body string
	var off bool
	if s.section == "essay" {
		e := c.Essays[i]
		name, off = e.Name, e.Disabled
		body = "关联原因：" + associations(c, e.ID) + "\n\n" + e.Body
	} else {
		r := c.Reasons[i]
		name, off = r.Name, r.Disabled
		body = "默认小作文：" + view.Text(c.Essays[c.EssayIndex(r.Essay)].Name, 80) + "\n专属公开说明：" + r.Public
		if !off && c.Default != r.ID {
			s.add("设为默认", "default", i)
		}
		if r.ID != "custom" {
			if i > 0 {
				s.add("上移", "up", i)
			}
			if i < len(c.Reasons)-2 {
				s.add("下移", "down", i)
			}
		}
		s.edit("专属公开说明", "specific", i)
	}
	s.edit("编辑", s.section, i)
	if s.section == "essay" || c.Reasons[i].ID != "custom" {
		label := "停用"
		if off {
			label = "恢复"
		}
		s.add(label, "toggle", i)
	}
	if !off {
		s.add("模拟预览", "preview", i)
	}
	s.add("返回列表", s.section, i/5*5)
	s.pages = templates.Split(body, 4000)
	s.name = name
	return a.settingPages(who, s, 0)
}
func (a *App) settingPages(who caller, s settings, page int) reply {
	var keep []settingButton
	for _, b := range s.buttons {
		if b.op != "page" {
			keep = append(keep, b)
		}
	}
	s.buttons = keep
	if page > 0 {
		s.add("上一页", "page", page-1)
	}
	if page+1 < len(s.pages) {
		s.add("下一页", "page", page+1)
	}
	heading := s.name
	if s.next != nil {
		heading = "确认修改 · 全服共享"
	}
	title := fmt.Sprintf("%s · %d/%d", view.Text(heading, 120), page+1, len(s.pages))
	return a.settingsCard(who, s, title, s.pages[page])
}
func (a *App) settingAction(ctx context.Context, who caller, p community.Principal, act action) reply {
	s := *act.panel.draft.settings
	cmd := s.buttons[act.page]
	i := cmd.index
	c, err := templates.Load(ctx, a.jobs.mod.DB)
	if err != nil || c.Revision != s.revision {
		return plain(staleNotice)
	}
	switch cmd.op {
	case "home":
		return a.settingsHome(ctx, who)
	case "essay", "reason", "public":
		return a.settingList(who, c, cmd.op, i)
	case "item":
		return a.settingItem(who, c, s, i)
	case "common":
		s.buttons = nil
		s.edit("重新验证指引", "verify", 0)
		s.edit("规则与申诉说明", "appeal", 0)
		s.add("返回配置", "home", 0)
		return a.settingsCard(who, s, "通用私信设置", "选择要编辑的正文与链接。适用于全服新提交。")
	case "toggle", "up", "down", "default":
		return a.reviewSetting(who, c, s, cmd.op)
	case "page":
		return a.settingPages(who, s, i)
	case "preview":
		key, essay := c.Default, "auto"
		if s.section == "reason" {
			key = c.Reasons[i].ID
		}
		if s.section == "essay" {
			essay = c.Essays[i].ID
		}
		sample, err := c.Resolve(key, "虚构示例原因", essay)
		if err != nil {
			return plain(staleNotice)
		}
		s = settings{revision: c.Revision, name: "模拟预览 · 全服共享", sample: sample, pages: samplePages(sample)}
		if a.jobs.writes.Moderation {
			s.add("发送测试私信给我", "test", 0)
		}
		s.add("返回配置", "home", 0)
		return a.settingPages(who, s, 0)
	case "test":
		if !a.jobs.writes.Moderation {
			return plain(denied)
		}
		parts := s.sample.Direct(mockImpact, 2, 5, true)
		for j, text := range parts {
			r := a.jobs.mod.Platform.Deliver(ctx, community.Delivery{Kind: "dm", Guild: p.Guild, User: p.User, Text: text})
			if r.Outcome != community.Done {
				status := "发送失败"
				if r.Outcome != community.Failed {
					status = "结果未知"
				}
				return plain(fmt.Sprintf("测试私信已送达 %d/%d 段，第 %d 段%s，已停止。", j, len(parts), j+1, status))
			}
		}
		return plain(fmt.Sprintf("已向你发送测试私信，共 %d 段。", len(parts)))
	case "save":
		if !a.jobs.writes.Moderation || s.next == nil {
			return plain(denied)
		}
		msg, err := a.jobs.mod.SaveNotices(ctx, p, *s.next, s.change)
		if errors.Is(err, storage.ErrChanged) {
			return plain(staleNotice)
		}
		if err != nil {
			return plain("保存失败，请重新打开配置核对。")
		}
		return plain(msg)
	case "discard":
		return plain("已放弃，配置未修改。")
	}
	return plain(expired)
}

func (a *App) settingForm(ctx context.Context, e *events.InteractionCreate, who caller, s settings, cmd settingButton) error {
	c, err := templates.Load(ctx, a.jobs.mod.DB)
	if err != nil || c.Revision != s.revision {
		return private(ctx, e, staleNotice)
	}
	if cmd.op != "again" {
		s = settings{revision: c.Revision, section: cmd.op, index: cmd.index}
		i := s.index
		switch s.section {
		case "essay":
			if i >= 0 {
				s.name, s.body = c.Essays[i].Name, c.Essays[i].Body
			}
		case "reason":
			if i >= 0 {
				s.name, s.binding = c.Reasons[i].Name, c.Reasons[i].Essay
			}
		case "verify":
			s.body = c.Verify
		case "appeal":
			s.body = c.Appeal
		case "public":
			s.body = c.Public
		case "specific":
			s.body = c.Reasons[i].Public
		}
	}
	labels := map[string]string{"essay": "私信小作文", "reason": "处罚原因", "verify": "重新验证指引及链接", "appeal": "社区规则、申诉说明及链接", "public": "通用公开说明", "specific": "原因专属公开说明"}
	title := labels[s.section]
	m := discord.NewModalCreate("", title+" · 全服共享")
	if s.section == "essay" || s.section == "reason" && (s.index < 0 || c.Reasons[s.index].ID != "custom") {
		m = m.AddLabel("名称", discord.NewShortTextInput("name").WithValue(s.name).WithRequired(true).WithMaxLength(80))
	}
	if s.section == "reason" {
		menu := discord.NewStringSelectMenu("binding", "请选择默认小作文").WithRequired(true).WithMinValues(1).WithMaxValues(1)
		for _, item := range c.Essays {
			if !item.Disabled {
				menu.Options = append(menu.Options, discord.NewStringSelectMenuOption(item.Name, item.ID).WithDefault(item.ID == s.binding))
			}
		}
		m = m.AddLabel("默认小作文", modalMenu{menu})
	} else {
		m = m.AddLabel(title, discord.NewParagraphTextInput("body").WithRequired(s.section != "public" && s.section != "specific").WithMaxLength(4000).WithValue(s.body))
	}
	return a.modal(ctx, e, who, draft{settings: &s}, m)
}
func (a *App) submitSetting(ctx context.Context, who caller, s settings, data discord.ModalSubmitInteractionData) reply {
	c, err := templates.Load(ctx, a.jobs.mod.DB)
	if err != nil || c.Revision != s.revision {
		return plain(staleNotice)
	}
	if s.section == "essay" || s.section == "reason" && (s.index < 0 || c.Reasons[s.index].ID != "custom") {
		s.name = strings.TrimSpace(data.Text("name"))
	}
	if s.section == "reason" {
		s.binding = ""
		if v := data.StringValues("binding"); len(v) == 1 {
			s.binding = v[0]
		}
	} else {
		s.body = data.Text("body")
	}
	return a.reviewSetting(who, c, s, "edit")
}
