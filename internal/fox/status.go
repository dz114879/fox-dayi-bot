package fox

import (
	"context"
	"fmt"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/view"
)

func (a *App) SetConnectionStats(fn func() (int, int64)) { a.connection = fn }
func (a *App) statusView(ctx context.Context, id string, page int) reply {
	now := a.now()
	state, latency := a.status()
	cmds, failures := a.meter.Count(now, 0, 0)
	s := ops.Status{Start: a.start, Now: now, Gateway: state, Latency: latency, Configured: len(a.cfg.Guilds), Commands: len(Commands()), Today: cmds, Errors: failures, DB: a.store.DB(), Database: a.cfg.Database, OCR: "已关闭"}
	s.Workflows = "广播 · " + a.jobs.label("broadcast") + "　处罚 · " + a.jobs.label("punish")
	if a.connection != nil {
		s.Guilds, s.Reconnects = a.connection()
	}
	if a.ocr != nil {
		active, wait := a.ocr.Load()
		s.OCR = fmt.Sprintf("Tesseract · 运行 %d · 等待 %d / %d", active, wait, a.cfg.OCR.Queue)
	}
	var text string
	switch page {
	case 0:
		text = ops.Overview(s)
	case 1:
		text = ops.System(s)
	case 2:
		text = ops.Runtime(s)
	case 3:
		text = ops.Business(ctx, s)
	default:
		return plain(expired)
	}
	if id == "" {
		return plain(text)
	}
	buttons := []discord.ActionRowSubComponent{}
	for n, label := range []string{"概览", "系统环境", "运行时", "业务统计"} {
		buttons = append(buttons, discord.NewSecondaryButton(label, buttonID(id, "status", n)).WithDisabled(n == page))
	}
	buttons = append(buttons, discord.NewPrimaryButton("刷新", buttonID(id, "refresh", page)))
	return reply{text: view.Clip(text, 1900), rows: []discord.LayoutComponent{discord.NewActionRow(buttons...), discord.NewActionRow(discord.NewSecondaryButton("关闭", buttonID(id, "close", 0)))}}
}
func (a *App) ping(ctx context.Context, e *events.InteractionCreate, who caller) error {
	if who.tier != config.Owner {
		return private(ctx, e, denied)
	}
	id := a.panels.add(who, panel{kind: statusPanel}, a.now())
	page := a.statusView(ctx, id, 0)
	return private(ctx, e, page.text, page.rows...)
}
