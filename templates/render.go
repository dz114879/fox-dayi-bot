package templates

import (
	"fmt"
	"fox-dayi-bot/internal/view"
	"strings"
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
