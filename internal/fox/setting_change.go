package fox

import (
	"fmt"
	"slices"
	"strings"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/view"
	"fox-dayi-bot/templates"
)

const mockImpact = "- 示例社区（示例身份组）"

func samplePages(s templates.Snapshot) []string {
	dm := s.Direct(mockImpact, 2, 5, true)
	pages := []string{"**模拟公告**\n" + s.Announcement("10001", "10002", 2, 5, 128)}
	for i, part := range dm {
		pages = append(pages, fmt.Sprintf("**模拟私信 · 第 %d/%d 段**\n%s", i+1, len(dm), part))
	}
	return pages
}
func attachments(key, old, new string, added bool) []community.TextFile {
	if old == new {
		return nil
	}
	if added {
		return []community.TextFile{{Name: key + "-新增.txt", Text: new}}
	}
	return []community.TextFile{{Name: key + "-修改前.txt", Text: old}, {Name: key + "-修改后.txt", Text: new}}
}
func switchLabel(off bool) string {
	if off {
		return "停用 → 启用"
	}
	return "启用 → 停用"
}

// Work on copies so failed validation and abandoned edits never mutate the
// original panel. Summaries contain labels, not copies of private long text.
func (s settings) propose(c templates.Set, op string) (templates.Set, moderation.NoticeChange, templates.Snapshot, error) {
	n := c
	n.Reasons = slices.Clone(c.Reasons)
	n.Essays = slices.Clone(c.Essays)
	i := s.index
	key, essay := c.Default, "auto"
	change := moderation.NoticeChange{Action: "编辑"}
	var old string
	switch s.section {
	case "essay":
		e := templates.Essay{ID: fmt.Sprintf("essay-%d", c.Revision+1)}
		if i < 0 {
			change.Action = "新增"
			i = len(n.Essays)
			n.Essays = append(n.Essays, e)
		} else {
			e = c.Essays[i]
		}
		old = e.Body
		before := e.Name
		if op == "toggle" {
			change.Action = "切换状态"
			change.Summary = switchLabel(e.Disabled)
			e.Disabled = !e.Disabled
		} else {
			e.Name, e.Body = s.name, s.body
			change.Files = attachments(e.ID, old, e.Body, s.index < 0)
			if before != "" && before != e.Name {
				change.Summary = view.Text(before, 80) + " → " + view.Text(e.Name, 80) + "\n"
			}
			if len(change.Files) > 0 {
				change.Summary += "教育正文已更新"
			}
		}
		n.Essays[i] = e
		change.Object = "小作文 · " + view.Text(e.Name, 80)
		change.Summary += "\n关联原因：" + associations(n, e.ID)
		essay = e.ID
	case "reason":
		r := templates.Reason{ID: fmt.Sprintf("reason-%d", c.Revision+1)}
		if i < 0 {
			change.Action = "新增"
			i = len(n.Reasons) - 1
			n.Reasons = slices.Insert(n.Reasons, i, r)
		} else {
			r = c.Reasons[i]
		}
		key = r.ID
		switch op {
		case "default":
			change.Action = "设置默认原因"
			change.Summary = view.Text(c.Reasons[c.ReasonIndex(c.Default)].Name, 80) + " → " + view.Text(r.Name, 80)
			n.Default = r.ID
		case "toggle":
			change.Action = "切换状态"
			change.Summary = switchLabel(r.Disabled)
			n.Reasons[i].Disabled = !r.Disabled
		case "up", "down":
			j := i - 1
			if op == "down" {
				j = i + 1
			}
			change.Action = "调整顺序"
			change.Summary = fmt.Sprintf("第 %d 项 → 第 %d 项", i+1, j+1)
			n.Reasons[i], n.Reasons[j] = n.Reasons[j], n.Reasons[i]
		case "edit":
			j := c.EssayIndex(s.binding)
			if j < 0 || c.Essays[j].Disabled {
				return n, change, templates.Snapshot{}, fmt.Errorf("请选择启用的小作文")
			}
			if s.index >= 0 {
				change.Summary = view.Text(r.Name, 80) + " → " + view.Text(s.name, 80) + "\n默认小作文：" + view.Text(c.Essays[c.EssayIndex(r.Essay)].Name, 80) + " → "
			} else {
				change.Summary = "默认小作文："
			}
			change.Summary += view.Text(c.Essays[j].Name, 80)
			r.Name, r.Essay = s.name, s.binding
			n.Reasons[i] = r
		}
		change.Object = "处罚原因 · " + view.Text(r.Name, 80)
	default:
		file := s.section
		change.Summary = "适用于所有原因"
		switch s.section {
		case "verify":
			old, n.Verify = n.Verify, s.body
			change.Object = "重新验证指引"
		case "appeal":
			old, n.Appeal = n.Appeal, s.body
			change.Object = "规则与申诉说明"
		case "public":
			old, n.Public = n.Public, s.body
			change.Object = "通用公开说明"
		case "specific":
			r := &n.Reasons[i]
			key = r.ID
			file += "-" + key
			old, r.Public = r.Public, s.body
			change.Object = "原因专属公开说明"
			change.Summary = "适用于：" + view.Text(r.Name, 80)
		}
		change.Files = attachments(file, old, s.body, false)
	}
	if err := n.Validate(); err != nil {
		return n, change, templates.Snapshot{}, err
	}
	// Disabled entries have no outgoing effect; their exact text is still shown.
	sample, err := n.Resolve(key, "虚构示例原因", essay)
	if err != nil && !n.Reasons[n.ReasonIndex(key)].Disabled && (essay == "auto" || !n.Essays[n.EssayIndex(essay)].Disabled) {
		return n, change, sample, err
	}
	return n, change, sample, nil
}
func (a *App) reviewSetting(who caller, c templates.Set, s settings, op string) reply {
	n, change, sample, err := s.propose(c, op)
	s.buttons = nil
	if err != nil {
		if op == "edit" {
			s.edit("重新编辑", "again", 0)
		}
		s.add("放弃", "discard", 0)
		return a.settingsCard(who, s, "无法保存", err.Error())
	}
	s.next = &n
	s.change = change
	text := "**" + change.Action + " · " + change.Object + "**\n全服新提交生效，既有预约不变。\n" + change.Summary
	if op == "edit" && s.section != "reason" {
		if strings.TrimSpace(s.body) == "" {
			text += "\n（清空说明）"
		} else {
			text += "\n\n" + s.body
		}
	}
	s.pages = templates.Split(text, 4000)
	if sample.Body != "" {
		s.pages = append(s.pages, samplePages(sample)...)
	}
	if a.jobs.writes.Moderation {
		s.add("确认保存", "save", 0)
	}
	if op == "edit" {
		s.edit("继续编辑", "again", 0)
	}
	s.add("放弃", "discard", 0)
	return a.settingPages(who, s, 0)
}
