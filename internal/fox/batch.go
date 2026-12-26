package fox

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/view"
)

func (a *App) batch(ctx context.Context, who caller, op string, d discord.SlashCommandInteractionData) reply {
	if who.tier != config.Owner {
		return plain(denied)
	}
	if op == "导出" {
		b, n, err := a.store.Export(ctx)
		if err != nil {
			return a.dbFeedback(err)
		}
		return reply{text: fmt.Sprintf("全服 API 速查表 · %d 条，仅你可见。", n), files: []*discord.File{discord.NewFile("fox-hosts.json", "API 速查表", bytes.NewReader(b))}}
	}
	file, ok := d.OptAttachment("名单")
	if !ok || !strings.HasSuffix(strings.ToLower(file.Filename), ".json") {
		return plain("请上传 JSON 名单文件。")
	}
	raw, err := a.fetch(ctx, file, catalog.MaxBatchBytes)
	if err != nil {
		return plain("名单附件读取失败，请检查文件来源和大小（最多 2 MiB）。")
	}
	plan, err := a.store.Preview(ctx, raw)
	if err != nil {
		return plain(err.Error())
	}
	var names strings.Builder
	names.WriteString(plan.Describe())
	for _, e := range plan.Add {
		fmt.Fprintf(&names, "新增 %s · %s\n", e.Host, verdict(e))
	}
	report := names.String()
	res := plain("**全服名单导入预览**\n" + view.Clip(report, 1200))
	if len(report) > 1200 {
		res.files = []*discord.File{discord.NewFile("fox-import-report.txt", "逐行核对结果", strings.NewReader(report))}
	}
	if plan.Blocked && !plan.CanResolve() {
		res.text += "\n请先解决冲突或格式问题，再重新导入。"
		return res
	}
	if len(plan.Add) == 0 && !plan.CanResolve() {
		res.text += "\n名单已经一致。"
		return res
	}
	id := a.panels.add(who, panel{kind: importPanel, batch: &plan, decisions: make([]byte, len(plan.Conflicts))}, a.now())
	if id == "" {
		return plain(busy)
	}
	if plan.CanResolve() {
		res.text += fmt.Sprintf("\n\n**%d 条冲突** · 选择新结论时，名称和说明也会使用文件中的内容。选好后需确认导入。", len(plan.Conflicts))
		res.rows = conflictOptions(id)
		return res
	}
	res.text += "\n确认后会新增全服规则。"
	res.rows = []discord.LayoutComponent{discord.NewActionRow(discord.NewPrimaryButton("确认导入", buttonID(id, "import", 0)), discord.NewSecondaryButton("取消", buttonID(id, "close", 0)))}
	return res
}
