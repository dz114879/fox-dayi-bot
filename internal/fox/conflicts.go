package fox

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/disgoorg/disgo/discord"
)

const (
	keepOld byte = 1
	takeNew byte = 2
)

func conflictOptions(id string) []discord.LayoutComponent {
	return []discord.LayoutComponent{discord.NewActionRow(
		discord.NewSecondaryButton("全部保留旧结论", buttonID(id, "keepAll", 0)),
		discord.NewPrimaryButton("全部使用新结论", buttonID(id, "replaceAll", 0)),
		discord.NewSecondaryButton("手动选择保留结论", buttonID(id, "manual", 0)),
		discord.NewSecondaryButton("取消", buttonID(id, "close", 0)))}
}

func (a *App) resolveImport(who caller, act action) reply {
	s := act.panel
	if !a.panels.consume(act.id) {
		return plain(expired)
	}
	conflicts := s.batch.Conflicts
	n, pos := len(conflicts), act.page
	// A click may share the previous panel snapshot with an in-flight interaction.
	s.decisions = slices.Clone(s.decisions)
	manual := true
	switch act.operation {
	case "keepAll", "replaceAll":
		choice := keepOld
		if act.operation == "replaceAll" {
			choice = takeNew
		}
		for i := range s.decisions {
			s.decisions[i] = choice
		}
		manual = false
	case "pickOld", "pickNew":
		s.decisions[pos] = keepOld
		if act.operation == "pickNew" {
			s.decisions[pos] = takeNew
		}
		if next := bytes.IndexByte(s.decisions, 0); next >= 0 {
			pos = next
		}
	}
	id := a.panels.add(who, s, a.now())
	if id == "" {
		return plain(busy)
	}
	keep := bytes.Count(s.decisions, []byte{keepOld})
	replace := bytes.Count(s.decisions, []byte{takeNew})
	pending := n - keep - replace
	text := fmt.Sprintf("**导入核对** · 新增 %d 条 · 保留旧结论 %d 条 · 使用新结论 %d 条 · 待选 %d 条\n新结论会同时替换名称和说明。", len(s.batch.Add), keep, replace, pending)
	var rows []discord.LayoutComponent
	if manual {
		c := conflicts[pos]
		text += fmt.Sprintf("\n\n**冲突 %d / %d** · %s\n旧记录 %s\n新记录 %s", pos+1, n, []string{"待选", "已选旧结论", "已选新结论"}[s.decisions[pos]], describe(c.Old), describe(c.New))
		rows = append(rows, discord.NewActionRow(
			discord.NewSecondaryButton("上一条", buttonID(id, "review", max(0, pos-1))).WithDisabled(pos == 0),
			discord.NewSecondaryButton("保留旧结论", buttonID(id, "pickOld", pos)),
			discord.NewPrimaryButton("使用新结论", buttonID(id, "pickNew", pos)),
			discord.NewSecondaryButton("下一条", buttonID(id, "review", pos+1)).WithDisabled(pos+1 >= n)))
	}
	rows = append(rows, conflictOptions(id)...)
	if pending == 0 {
		rows = append(rows, discord.NewActionRow(discord.NewSuccessButton("确认导入", buttonID(id, "import", 0))))
	}
	return reply{text: text, rows: rows}
}
