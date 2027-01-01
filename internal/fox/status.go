package fox

import (
	"context"
	"fmt"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/ops"
	"time"
)

func (a *App) ping(ctx context.Context, e *events.InteractionCreate, who caller) error {
	if who.tier < config.Trusted {
		return private(ctx, e, denied)
	}
	ms := "未知"
	if _, d := a.status(); d > 0 {
		ms = fmt.Sprintf("%d ms", d.Milliseconds())
	}
	n := int64(max(0, a.now().Sub(a.start)) / time.Minute)
	text := fmt.Sprintf("**Pong!**　延迟 `%s` · 已运行 `%d天 %d小时 %d分钟` · `v%s`", ms, n/1440, n/60%24, n%60, ops.Version)
	return respond(ctx, e, discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{Content: text, AllowedMentions: quiet})
}
