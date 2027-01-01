// Package discordapi translates REST objects at the Discord boundary. Always
// read source-channel permissions afresh, independently for caller and bot.
package discordapi

import (
	"context"
	"errors"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"

	"fox-dayi-bot/internal/community"
)

type ID = community.ID
type Reader struct{ API rest.Rest }

var _ community.MessageReader = Reader{}

func (r Reader) Member(ctx context.Context, g, u ID) (community.Member, error) {
	m, err := r.API.GetMember(g, u, rest.WithCtx(ctx))
	if errors.Is(err, &rest.Error{Code: rest.JSONErrorCodeUnknownMember}) {
		return community.Member{}, nil
	}
	if err != nil || m == nil || m.User.ID != u || m.GuildID != 0 && m.GuildID != g {
		return community.Member{}, community.ErrUnavailable
	}
	return community.Member{Present: true, Bot: m.User.Bot, Roles: m.RoleIDs, Name: m.User.Username}, nil
}
func (r Reader) channel(ctx context.Context, ch ID) (discord.GuildChannel, error) {
	raw, err := r.API.GetChannel(ch, rest.WithCtx(ctx))
	if errors.Is(err, &rest.Error{Code: rest.JSONErrorCodeUnknownChannel}) {
		return nil, community.ErrDenied
	}
	c, ok := raw.(discord.GuildChannel)
	if err != nil || !ok || c.ID() != ch || c.GuildID() == 0 || c.Flags().Has(discord.ChannelFlagObfuscated) {
		return nil, community.ErrUnavailable
	}
	return c, nil
}
func (r Reader) Channel(ctx context.Context, ch ID) (community.Channel, error) {
	c, err := r.channel(ctx, ch)
	if errors.Is(err, community.ErrDenied) {
		return community.Channel{ID: ch, Missing: true}, nil
	}
	if err != nil {
		return community.Channel{}, err
	}
	switch c.Type() {
	case discord.ChannelTypeGuildText, discord.ChannelTypeGuildVoice, discord.ChannelTypeGuildStageVoice, discord.ChannelTypeGuildNews,
		discord.ChannelTypeGuildPublicThread, discord.ChannelTypeGuildPrivateThread, discord.ChannelTypeGuildNewsThread:
	default:
		return community.Channel{}, community.ErrInvalid
	}
	return community.Channel{ID: ch, Guild: c.GuildID(), Voice: c.Type() == discord.ChannelTypeGuildVoice || c.Type() == discord.ChannelTypeGuildStageVoice, PrivateThread: c.Type() == discord.ChannelTypeGuildPrivateThread}, nil
}
func Source(m discord.Message, guild ID) community.Message {
	return community.Message{Guild: guild, Channel: m.ChannelID, ID: m.ID, Author: m.Author.ID, Name: m.Author.Username, Bot: m.Author.Bot}
}
func (r Reader) Message(ctx context.Context, ch, id ID) (community.Message, error) {
	c, err := r.channel(ctx, ch)
	if err != nil {
		return community.Message{}, err
	}
	m, err := r.API.GetMessage(ch, id, rest.WithCtx(ctx))
	if err != nil || m == nil || m.ChannelID != ch || m.ID != id || m.GuildID != nil && *m.GuildID != c.GuildID() {
		return community.Message{}, community.ErrInvalid
	}
	return Source(*m, c.GuildID()), nil
}

func (r Reader) Access(ctx context.Context, ch, user ID) (community.Access, error) {
	c, err := r.channel(ctx, ch)
	if err != nil {
		return community.Access{}, err
	}
	g := c.GuildID()
	guild, err := r.API.GetGuild(g, false, rest.WithCtx(ctx))
	if err != nil || guild == nil || guild.ID != g || guild.OwnerID == 0 {
		return community.Access{}, community.ErrUnavailable
	}
	m, err := r.API.GetMember(g, user, rest.WithCtx(ctx))
	if err != nil || m == nil || m.User.ID != user || m.GuildID != 0 && m.GuildID != g {
		return community.Access{}, community.ErrUnavailable
	}
	perm, err := r.channelPermissions(ctx, c, *guild, *m)
	if err != nil {
		return community.Access{}, err
	}
	a := community.Access{View: perm.Has(discord.PermissionViewChannel), History: perm.Has(discord.PermissionReadMessageHistory), Connect: perm.Has(discord.PermissionConnect), ManageThreads: perm.Has(discord.PermissionManageThreads)}
	a.ThreadMember = c.Type() == discord.ChannelTypeGuildPrivateThread && !a.ManageThreads
	return a, nil
}

func (r Reader) channelPermissions(ctx context.Context, c discord.GuildChannel, g discord.RestGuild, m discord.Member) (discord.Permissions, error) {
	ch := c.ID()
	private := c.Type() == discord.ChannelTypeGuildPrivateThread
	if private || c.Type() == discord.ChannelTypeGuildPublicThread || c.Type() == discord.ChannelTypeGuildNewsThread {
		parentID := c.ParentID()
		if parentID == nil || *parentID == 0 {
			return 0, community.ErrDenied
		}
		parent, err := r.channel(ctx, *parentID)
		if err != nil || parent.GuildID() != g.ID {
			return 0, community.ErrDenied
		}
		c = parent
	}
	perm, err := permissions(g, m, c.PermissionOverwrites())
	if err != nil {
		return 0, err
	}
	if private && !perm.Has(discord.PermissionManageThreads) {
		membership, err := r.API.GetThreadMember(ch, m.User.ID, false, rest.WithCtx(ctx))
		if err != nil || membership == nil || membership.UserID != m.User.ID || membership.ThreadID != ch {
			return 0, community.ErrDenied
		}
	}
	return perm, nil
}

func permissions(g discord.RestGuild, m discord.Member, overwrites discord.PermissionOverwrites) (discord.Permissions, error) {
	if g.OwnerID == m.User.ID {
		return discord.PermissionsAll, nil
	}
	perms := map[ID]discord.Permissions{}
	for _, r := range g.Roles {
		perms[r.ID] = r.Permissions
	}
	p, ok := perms[g.ID]
	if !ok {
		return 0, community.ErrUnavailable
	}
	var allow, deny discord.Permissions
	for _, role := range m.RoleIDs {
		if role == g.ID {
			continue
		}
		bits, ok := perms[role]
		if !ok {
			return 0, community.ErrUnavailable
		}
		p |= bits
		if sub, ok := overwrites.Role(role); ok {
			allow |= sub.Allow
			deny |= sub.Deny
		}
	}
	if p.Has(discord.PermissionAdministrator) {
		return discord.PermissionsAll, nil
	}
	if all, ok := overwrites.Role(g.ID); ok {
		p = (p &^ all.Deny) | all.Allow
	}
	p = (p &^ deny) | allow
	if own, ok := overwrites.Member(m.User.ID); ok {
		p = (p &^ own.Deny) | own.Allow
	}
	if m.CommunicationDisabledUntil != nil && m.CommunicationDisabledUntil.After(time.Now()) {
		p &= discord.PermissionViewChannel | discord.PermissionReadMessageHistory
	}
	return p, nil
}

// Labels is optional display metadata. Never use names to decide a role write.
func (r Reader) Labels(ctx context.Context, id ID) map[ID]string {
	g, err := r.API.GetGuild(id, false, rest.WithCtx(ctx))
	if err != nil || g == nil || g.ID != id {
		return nil
	}
	names := map[ID]string{id: g.Name}
	for _, role := range g.Roles {
		if role.ID != id {
			names[role.ID] = role.Name
		}
	}
	return names
}
