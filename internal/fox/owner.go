package fox

import (
	"context"
	"net/url"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/view"
)

type messageLink struct{ guild, channel, message snowflake.ID }

func parseLink(s string) (messageLink, bool) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawPath != "" || u.Fragment != "" {
		return messageLink{}, false
	}
	switch strings.ToLower(u.Host) {
	case "discord.com", "canary.discord.com", "ptb.discord.com", "discordapp.com":
	default:
		return messageLink{}, false
	}
	parts := strings.Split(strings.TrimSuffix(u.Path, "/"), "/")
	if len(parts) != 5 || parts[0] != "" || parts[1] != "channels" {
		return messageLink{}, false
	}
	g, e1 := config.ID(parts[2])
	c, e2 := config.ID(parts[3])
	m, e3 := config.ID(parts[4])
	return messageLink{g, c, m}, e1 == nil && e2 == nil && e3 == nil
}

// Discord's REST Message does not necessarily include a guild ID. Always verify
// the actual guild of the channel, including threads, before reading a message.
func (a *App) resolve(ctx context.Context, link messageLink) (*discord.Message, bool) {
	if _, ok := a.cfg.Guilds[link.guild]; !ok {
		return nil, false
	}
	ch, err := a.api.GetChannel(link.channel, rest.WithCtx(ctx))
	gc, ok := ch.(discord.GuildChannel)
	if err != nil || !ok || gc.ID() != link.channel || gc.GuildID() != link.guild {
		return nil, false
	}
	if _, ok := ch.(discord.MessageChannel); !ok {
		return nil, false
	}
	m, err := a.api.GetMessage(link.channel, link.message, rest.WithCtx(ctx))
	if err != nil || m == nil || m.ID != link.message || m.ChannelID != link.channel || (m.GuildID != nil && *m.GuildID != link.guild) {
		return nil, false
	}
	return m, true
}

func (a *App) ownerMessage(ctx context.Context, who caller, d discord.SlashCommandInteractionData) reply {
	link := messageLink{guild: who.guild, channel: who.channel}
	var target *discord.Message
	if raw, supplied := d.OptString("消息链接"); supplied {
		dest, ok := parseLink(raw)
		if !ok {
			return plain("消息链接格式无效，请复制 Discord 服务器内的消息链接。")
		}
		target, ok = a.resolve(ctx, dest)
		if !ok {
			return plain("无法核实目标消息，请确认服务器、链接和读取权限。")
		}
		link = dest
	}
	if d.CommandName() == "说话" {
		content := d.String("正文")
		if strings.TrimSpace(content) == "" || view.Units(content) > 2000 {
			return plain("正文需要 1～2000 个字符。")
		}
		message := discord.MessageCreate{
			Content: content,
			AllowedMentions: &discord.AllowedMentions{
				Parse:       []discord.AllowedMentionType{discord.AllowedMentionTypeUsers, discord.AllowedMentionTypeRoles, discord.AllowedMentionTypeEveryone},
				RepliedUser: true,
			},
		}
		if target != nil {
			message.MessageReference = &discord.MessageReference{
				GuildID: &link.guild, ChannelID: &link.channel, MessageID: &link.message, FailIfNotExists: true,
			}
		}
		sent, err := a.api.CreateMessage(link.channel, message, rest.WithCtx(ctx))
		if err != nil || sent == nil || sent.ID == 0 || sent.ChannelID != link.channel {
			return plain("发送未获确认，请先检查目标频道和发送权限。")
		}
		return plain("已发送。")
	}
	if target == nil {
		messages, err := a.api.GetMessages(who.channel, 0, 0, 0, 100, rest.WithCtx(ctx))
		if err != nil {
			return plain("无法读取当前频道的消息历史。")
		}
		for _, m := range messages[:min(100, len(messages))] {
			if m.ID != 0 && m.ChannelID == who.channel && m.Author.ID == a.botID && (m.GuildID == nil || *m.GuildID == who.guild) && (target == nil || m.ID > target.ID) {
				target = &m
			}
		}
		if target == nil {
			return plain("当前频道最近 100 条中没有 Fox 发出的消息。")
		}
	}
	if target.Author.ID != a.botID {
		return plain("只能撤回 Fox 发出的消息。")
	}
	if err := a.api.DeleteMessage(link.channel, target.ID, rest.WithCtx(ctx)); err != nil {
		return plain("撤回未获确认，请检查原消息和权限。")
	}
	return plain("已撤回。")
}
