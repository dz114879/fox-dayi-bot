package discordapi

import (
	"context"
	"slices"

	"fox-dayi-bot/internal/config"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
)

// Only fixed messages and resource IDs are safe to send to the operational log.
type Finding struct {
	Resource ID
	Reason   string
}

// CheckGuild gates startup. Runtime authorization is still checked per request.
// It only reads the current bot member, guild roles and configured channels.
func (r Reader) CheckGuild(ctx context.Context, id, bot ID, c config.Guild) []Finding {
	var issues []Finding
	add := func(resource ID, reason string) { issues = append(issues, Finding{resource, reason}) }
	g, err := r.API.GetGuild(id, false, rest.WithCtx(ctx))
	if err != nil || g == nil || g.ID != id || g.OwnerID == 0 {
		return []Finding{{id, "无法读取服务器和身份组"}}
	}
	m, err := r.API.GetMember(id, bot, rest.WithCtx(ctx))
	if err != nil || m == nil || m.User.ID != bot || !m.User.Bot || m.GuildID != 0 && m.GuildID != id {
		return []Finding{{id, "无法核对 Bot 成员身份"}}
	}
	base, err := permissions(*g, *m, nil)
	if err != nil {
		return []Finding{{id, "身份组清单缺少必要项目"}}
	}
	roles := make(map[ID]discord.Role, len(g.Roles))
	top := 0
	for _, role := range g.Roles {
		roles[role.ID] = role
		if slices.Contains(m.RoleIDs, role.ID) {
			top = max(top, role.Position)
		}
	}
	for _, trusted := range c.Roles {
		if _, ok := roles[trusted]; !ok {
			add(trusted, "答疑身份组缺失")
		}
	}
	if len(c.Remove) > 0 {
		if !base.Has(discord.PermissionManageRoles) {
			add(id, "缺少管理身份组权限")
		}
		// Delegated channels are checked with the management guild's member and roles.
		if len(c.Logs) == 0 && c.Management == 0 {
			add(id, "缺少管理日志频道，预约无法留证")
		}
	}
	for _, target := range c.Remove {
		role, ok := roles[target]
		switch {
		case !ok:
			add(target, "计划移除的身份组缺失")
		case role.Managed:
			add(target, "目标为集成托管身份组")
		case role.Position >= top:
			add(target, "请将 Bot 身份组移至目标身份组上方并复核顺序")
		}
	}
	channels := slices.Clone(c.Logs)
	if c.Vote != 0 && !slices.Contains(channels, c.Vote) {
		channels = append(channels, c.Vote)
	}
	for _, ch := range channels {
		if ctx.Err() != nil {
			add(id, "检查已中断，部分频道待复核")
			break
		}
		if reason := r.checkChannel(ctx, *g, *m, ch, slices.Contains(c.Logs, ch)); reason != "" {
			add(ch, reason)
		}
	}
	return issues
}

func (r Reader) checkChannel(ctx context.Context, g discord.RestGuild, m discord.Member, ch ID, logTarget bool) string {
	raw, err := r.channel(ctx, ch)
	if err != nil || raw.GuildID() != g.ID {
		return "频道无法读取或属于另一服务器"
	}
	perm := discord.PermissionSendMessages
	switch raw.Type() {
	case discord.ChannelTypeGuildPublicThread, discord.ChannelTypeGuildPrivateThread, discord.ChannelTypeGuildNewsThread:
		perm = discord.PermissionSendMessagesInThreads
	case discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews:
	case discord.ChannelTypeGuildVoice, discord.ChannelTypeGuildStageVoice:
		perm |= discord.PermissionConnect
	default:
		return "该频道类型无法直接投递管理消息"
	}
	resolved, err := r.channelPermissions(ctx, raw, g, m)
	if err != nil {
		return "无法核对频道权限或私有子区资格"
	}
	need := discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionEmbedLinks | perm
	if logTarget && !resolved.Has(discord.PermissionAttachFiles) {
		return "管理日志缺少附加文件权限"
	}
	if !resolved.Has(need) {
		return "请核对查看、读取历史、发送消息、嵌入链接及相应子区或语音权限"
	}
	return ""
}
