package templates

import (
	"fmt"
	"fox-dayi-bot/internal/view"
	"strings"
	"unicode/utf16"
)

func (s Snapshot) Announcement(target, actor string, weight, total int, booking int64) string {
	text := fmt.Sprintf("<@%s> 因%s被要求重新答题。执行者：<@%s>\n\n**本次计作：** %d 次\n**累计处罚：** %d 次", target, s.Reason, actor, weight, total)
	for _, extra := range []string{s.Specific, s.Public} {
		if strings.TrimSpace(extra) != "" {
			text += "\n\n" + extra
		}
	}
	if booking > 0 {
		text += fmt.Sprintf("\n\n预约编号：#%d", booking)
	}
	return text
}

// Reserve space for both snowflakes, the cumulative count and the booking ID.
func FitsPublic(reason, specific, common string) bool {
	id := strings.Repeat("9", 20)
	s := Snapshot{Reason: reason, Specific: specific, Public: common}
	return view.Units(s.Announcement(id, id, 2, 1<<63-1, 1<<63-1)) <= 2000
}

// Split preserves every byte, including separators. Prefer whole sections to
// paragraphs, then lines, and only split a long line at a rune boundary.
func Split(text string, limit int) []string {
	if limit < 2 {
		panic("split limit must fit a surrogate pair")
	}
	var parts []string
	for view.Units(text) > limit {
		end := 0
		units := 0
		for i, r := range text {
			units += utf16.RuneLen(r)
			if units > limit {
				end = i
				break
			}
		}
		for _, sep := range []string{"\n\n", "\n"} {
			if i := strings.LastIndex(text[:end], sep); i > 0 && strings.TrimSpace(text[:i]) != "" {
				end = i + len(sep)
				break
			}
		}
		parts = append(parts, text[:end])
		text = text[end:]
	}
	if text != "" {
		parts = append(parts, text)
	}
	return parts
}
func (s Snapshot) Direct(impact string, weight, total int, test bool) []string {
	header := fmt.Sprintf("# === 重新答题通知 ===\n\n你好，\n\n由于 **%s**，你在以下服务器的一些身份组已被移除：\n\n%s\n\n本次计作 **%d 次**答题处罚，当前累计有效答题处罚 **%d 次**。", s.Reason, impact, weight, total)
	sections := []string{header, s.Body, s.Verify, s.Appeal}
	if test {
		sections[0] = "【模拟测试 · 未实际处罚】\n" + sections[0]
	}
	var parts []string
	pending := ""
	for i, section := range sections {
		if i < len(sections)-1 {
			section += "\n\n"
		}
		if strings.TrimSpace(pending) != "" && view.Units(pending+section) > 2000 {
			parts = append(parts, pending)
			pending = ""
		}
		split := Split(pending+section, 2000)
		if len(split) == 0 {
			continue
		}
		parts = append(parts, split[:len(split)-1]...)
		pending = split[len(split)-1]
	}
	if pending != "" {
		parts = append(parts, pending)
	}
	return parts
}
