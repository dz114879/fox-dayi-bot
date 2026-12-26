package main

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/discordapi"
	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

func restOptions() bot.ConfigOpt {
	// Keep Discord's HTTP/2 connection warm between interactions. A cold TLS
	// handshake can consume the entire initial response window on a slow route.
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.IdleConnTimeout = 10 * time.Minute
	tr.HTTP2 = &http.HTTP2Config{SendPingTimeout: 20 * time.Second, PingTimeout: 8 * time.Second}
	return bot.WithRestClientConfigOpts(
		rest.WithHTTPClient(&http.Client{Transport: tr, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}),
		rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0)),
	)
}

func checkGuild(ctx context.Context, reader discordapi.Reader, guild, botID snowflake.ID, settings config.Guild) bool {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	issues := reader.CheckGuild(ctx, guild, botID, settings)
	for _, issue := range issues {
		slog.Warn("服务器权限检查", "guild", guild.String(), "resource", issue.Resource.String(), "reason", issue.Reason)
	}
	return len(issues) == 0
}

// This path does not open SQLite, start a gateway, register commands or
// construct a webhook. It ignores all mutation switches in the configuration.
func permissionCheck(ctx context.Context, path, token string, extra ...bot.ConfigOpt) error {
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return errors.New("请通过环境变量 DISCORD_BOT_TOKEN 提供凭据")
	}
	opts := []bot.ConfigOpt{bot.WithLogger(slog.New(slog.DiscardHandler)), restOptions()}
	client, err := disgo.New(token, append(opts, extra...)...)
	if err != nil {
		return errors.New("Discord 只读客户端初始化失败")
	}
	defer func() {
		finish, stop := context.WithTimeout(context.Background(), 4*time.Second)
		defer stop()
		client.Close(finish)
	}()
	reader := discordapi.Reader{API: client.Rest}
	ok := true
	for _, g := range slices.Sorted(maps.Keys(cfg.Guilds)) {
		if ctx.Err() != nil {
			return errors.New("检查已中断")
		}
		if !checkGuild(ctx, reader, g, client.ApplicationID, cfg.Guilds[g]) {
			ok = false
			continue
		}
		slog.Info("已核对服务器的身份组及配置频道", "guild", g.String())
	}
	if !ok {
		return errors.New("请处理上述权限检查项")
	}
	return nil
}
