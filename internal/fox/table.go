package fox

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/view"
)

func actor(who caller) catalog.Actor {
	return catalog.Actor{User: who.user.String(), Guild: who.guild.String()}
}

func (a *App) dbFeedback(err error) reply {
	for _, issue := range []error{catalog.ErrInvalid, catalog.ErrMissing, catalog.ErrDuplicate, catalog.ErrChanged, catalog.ErrHost} {
		if errors.Is(err, issue) {
			return plain(issue.Error() + "。")
		}
	}
	a.Failure(ops.Database, 0)
	return plain("速查表读写异常，请核对名单或联系 Owner。")
}

func verdict(e catalog.Entry) string {
	switch e.Verdict {
	case catalog.Good:
		return "合规"
	case catalog.Bad:
		return "违规"
	}
	return "未知"
}

func describe(e catalog.Entry) string {
	body := fmt.Sprintf("`%s` · %s · %s", e.Host, verdict(e), view.Text(e.Name, 80))
	if e.Note != "" {
		body += "\n" + view.Text(e.Note, 300)
	}
	return body
}

func (a *App) table(ctx context.Context, who caller, d discord.SlashCommandInteractionData) reply {
	if d.SubCommandName == nil {
		return plain("请从速查表选择操作。")
	}
	op := *d.SubCommandName
	switch op {
	case "导入", "导出":
		return a.batch(ctx, who, op, d)
	case "统计":
		good, bad, err := a.store.Counts(ctx)
		if err != nil {
			return a.dbFeedback(err)
		}
		return plain(fmt.Sprintf("**全服 API 速查表**\n共 %d 条 · 合规 %d 条 · 违规 %d 条", good+bad, good, bad))
	case "搜索":
		return a.searchTable(ctx, who, strings.TrimSpace(d.String("关键词")), "", 0)
	}
	key, err := catalog.Normalize(d.String("地址"))
	if err != nil {
		return a.dbFeedback(err)
	}
	switch op {
	case "查询":
		hit, err := a.store.Lookup(ctx, key)
		if errors.Is(err, catalog.ErrMissing) {
			return plain("`" + key + "` · 未知，暂无对应规则。")
		}
		if err != nil {
			return a.dbFeedback(err)
		}
		return plain("查询 `" + key + "`\n命中规则 " + describe(hit))
	case "添加", "修改":
		entry := catalog.Entry{Host: key, Name: strings.TrimSpace(d.String("名称")), Verdict: d.String("结论"), Note: strings.TrimSpace(d.String("说明"))}
		if op == "添加" {
			err = a.store.Add(ctx, actor(who), entry)
		} else {
			err = a.store.Edit(ctx, actor(who), entry)
		}
		if err != nil {
			return a.dbFeedback(err)
		}
		return plain("已" + op + "全服规则\n" + describe(entry))
	case "删除":
		e, err := a.store.Exact(ctx, key)
		if err != nil {
			return a.dbFeedback(err)
		}
		id := a.panels.add(who, panel{kind: deletePanel, entry: e}, a.now())
		if id == "" {
			return plain(busy)
		}
		return reply{text: "**确认从全服速查表删除这条规则？**\n" + describe(e),
			rows: []discord.LayoutComponent{discord.NewActionRow(
				discord.NewDangerButton("确认删除", buttonID(id, "delete", 0)),
				discord.NewSecondaryButton("取消", buttonID(id, "close", 0)),
			)}}
	}
	return plain(expired)
}

func (a *App) searchTable(ctx context.Context, who caller, q, id string, page int) reply {
	if q == "" {
		return plain("请输入域名或站点名称。")
	}
	entries, more, err := a.store.Search(ctx, q, page)
	if err != nil {
		return a.dbFeedback(err)
	}
	if len(entries) == 0 {
		if page == 0 {
			return plain("没有匹配的主机或站点。")
		}
		return plain("名单已变化，请重新搜索。")
	}
	var text strings.Builder
	fmt.Fprintf(&text, "**全服速查表 · 第 %d 页**", page+1)
	for _, e := range entries {
		fmt.Fprintf(&text, "\n`%s` · %s · %s", e.Host, verdict(e), view.Text(e.Name, 80))
	}
	if id == "" && !more {
		return plain(text.String())
	}
	if id == "" {
		id = a.panels.add(who, panel{kind: searchPanel, query: q}, a.now())
		if id == "" {
			return plain(busy)
		}
	}
	return reply{text: text.String(), rows: []discord.LayoutComponent{discord.NewActionRow(
		discord.NewSecondaryButton("上一页", buttonID(id, "page", max(0, page-1))).WithDisabled(page == 0),
		discord.NewSecondaryButton("下一页", buttonID(id, "page", page+1)).WithDisabled(!more),
		discord.NewSecondaryButton("关闭", buttonID(id, "close", 0)),
	)}}
}
