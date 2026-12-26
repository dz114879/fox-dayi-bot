package fox

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/view"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func (a *App) autocomplete(ctx context.Context, who caller, i discord.AutocompleteInteraction) discord.AutocompleteResult {
	out := discord.AutocompleteResult{Choices: []discord.AutocompleteChoice{}}
	d := i.Data
	if who.tier < config.Trusted || d.GuildID != nil && *d.GuildID != who.guild {
		return out
	}
	opt := d.Focused()
	q, ok := d.OptString(opt.Name)
	if !ok || opt.Type != discord.ApplicationCommandOptionTypeString {
		return out
	}
	ctx, stop := context.WithTimeout(ctx, 200*time.Millisecond)
	defer stop()
	switch d.CommandPath() {
	case "/定时广播/取消":
		if opt.Name != "编号" {
			return out
		}
		p := community.Principal{Guild: who.guild, User: who.user, Roles: i.Member().RoleIDs}
		items, err := a.jobs.bc.Cancellable(ctx, p, q)
		if err != nil {
			return out
		}
		for _, j := range items {
			body := strings.Join(strings.Fields(view.Text(j.Body, 70)), " ")
			label := view.Clip(fmt.Sprintf("#%d · %s · %s · %s", j.ID, broadcastState(j.Status), timing(j.Spec), body), 100)
			out.Choices = append(out.Choices, discord.AutocompleteChoiceString{Name: label, Value: strconv.FormatInt(j.ID, 10)})
		}
	case "/api速查表/查询", "/api速查表/添加", "/api速查表/修改", "/api速查表/删除":
		if opt.Name != "地址" {
			return out
		}
		entries, err := a.store.Suggestions(ctx, q)
		if err != nil {
			return out
		}
		for _, h := range entries {
			label := view.Clip(h.Host+" · "+verdict(h)+" · "+view.Text(h.Name, 80), 100)
			out.Choices = append(out.Choices, discord.AutocompleteChoiceString{Name: label, Value: h.Host})
		}
	}
	return out
}

// A lost HTTP reply can still leave a real private "thinking" response.
// Read it back via the current interaction, never replay a callback or side effect.
func (a *App) confirmDeferred(ctx context.Context, e *events.InteractionCreate, err error) bool {
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return false
	}
	check, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	m, problem := a.api.GetInteractionResponse(a.botID, e.Token(), rest.WithCtx(check))
	return problem == nil && m != nil && m.ID != 0 && m.ChannelID == e.Channel().ID() &&
		m.Author.ID == a.botID && m.Flags&discord.MessageFlagEphemeral != 0 && m.Flags&discord.MessageFlagLoading != 0
}
