package discordapi

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/view"
)

// Writer is attached only for the explicitly enabled workflows.
// The supplied client must disable retries and
// redirects for all requests that could change Discord state.
type Writer struct{ Reader }

var _ community.Platform = Writer{}

func outcome(err error) community.Outcome {
	if err == nil {
		return community.Done
	}
	var failure *rest.Error
	if errors.As(err, &failure) && failure.Response != nil {
		code := failure.Response.StatusCode
		if code >= 400 && code < 500 && code != 408 && failure.Code != rest.JSONErrorCodeUnknownMessage {
			return community.Failed
		}
	}
	return community.Unknown
}
func (w Writer) ChangeRole(ctx context.Context, c community.Change) community.Outcome {
	if c.CaseID <= 0 || c.ActionID <= 0 || c.Attempt < 1 || c.User == 0 || c.Guild == 0 || c.Role == 0 || c.Role == c.Guild {
		return community.Failed
	}
	audit := rest.WithReason(fmt.Sprintf("Fox case %d action %d attempt %d", c.CaseID, c.ActionID, c.Attempt))
	if c.Restore {
		return outcome(w.API.AddMemberRole(c.Guild, c.User, c.Role, audit, rest.WithCtx(ctx)))
	}
	return outcome(w.API.RemoveMemberRole(c.Guild, c.User, c.Role, audit, rest.WithCtx(ctx)))
}
func (w Writer) RoleExists(ctx context.Context, g, r ID) (bool, error) {
	roles, err := w.API.GetRoles(g, rest.WithCtx(ctx))
	if err != nil {
		return false, community.ErrUnavailable
	}
	everyone := false
	for _, role := range roles {
		if role.ID == r {
			return true, nil
		}
		if role.ID == g {
			everyone = true
		}
	}
	if !everyone {
		return false, community.ErrUnavailable
	}
	return false, nil
}
func VoteID(id int64, yes bool) string {
	answer := "no"
	if yes {
		answer = "yes"
	}
	return fmt.Sprintf("foxvote:%d:%s", id, answer)
}
func (w Writer) Deliver(ctx context.Context, d community.Delivery) community.Receipt {
	fail := community.Receipt{Outcome: community.Failed}
	if d.Guild == 0 {
		return fail
	}
	quiet := &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}, Users: []ID{}, Roles: []ID{}}
	msg := discord.MessageCreate{AllowedMentions: quiet}
	ch := d.Channel
	switch {
	case d.Kind == "clear_snapshot" || d.Kind == "clear_card" || d.Kind == "delete_original":
		if ch == 0 || d.Message == 0 {
			return fail
		}
		if d.Kind == "delete_original" {
			if d.Source.ID != d.Message || d.Source.Channel != ch || d.Source.Guild != d.Guild {
				return fail
			}
		} else if d.Source.ID == d.Message {
			return fail
		}
		err := w.API.DeleteMessage(ch, d.Message, rest.WithReason(fmt.Sprintf("Fox case %d %s", d.CaseID, d.Kind)), rest.WithCtx(ctx))
		return community.Receipt{Outcome: outcome(err), ID: d.Message}
	case d.Kind == "snapshot":
		s := d.Source
		if s.ID == 0 || s.Channel == 0 || s.Guild == 0 {
			return fail
		}
		msg.MessageReference = &discord.MessageReference{Type: discord.MessageReferenceTypeForward, GuildID: &s.Guild, ChannelID: &s.Channel, MessageID: &s.ID, FailIfNotExists: true}
	case d.Kind == "appointment" || d.Kind == "public":
		s := d.Source
		if ch != s.Channel || d.Guild != s.Guild || s.ID == 0 {
			return fail
		}
		msg.MessageReference = &discord.MessageReference{GuildID: &s.Guild, ChannelID: &s.Channel, MessageID: &s.ID, FailIfNotExists: true}
		if d.Kind == "public" {
			if d.Text == "" || view.Units(d.Text) > 2000 {
				return fail
			}
			msg.Content = d.Text
		} else {
			msg.Embeds = []discord.Embed{{Title: d.Title, Description: d.Text, Footer: &discord.EmbedFooter{Text: d.Footer}}}
		}
	case d.Kind == "notice_log":
		if ch == 0 || d.Text == "" || view.Units(d.Text) > 4096 {
			return fail
		}
		msg.Embeds = []discord.Embed{{Title: d.Title, Description: d.Text}}
		for _, f := range d.Files {
			msg.Files = append(msg.Files, discord.NewFile(f.Name, "text/plain; charset=utf-8", strings.NewReader(f.Text)))
		}
	case d.Kind == "broadcast":
		if view.Units(d.Text) > 2000 || d.Text == "" {
			return fail
		}
		msg.Content = d.Text
	case d.Kind == "dm" || strings.HasPrefix(d.Kind, "dm_") || strings.HasPrefix(d.Kind, "receipt_"):
		if d.User == 0 || d.Text == "" || view.Units(d.Text) > 4096 {
			return fail
		}
		dm, err := w.API.CreateDMChannel(d.User, rest.WithCtx(ctx))
		if err != nil || dm == nil || dm.ID() == 0 {
			return fail
		}
		ch = dm.ID()
		if strings.HasPrefix(d.Kind, "receipt_") {
			msg.Embeds = []discord.Embed{{Description: d.Text}}
		} else {
			if view.Units(d.Text) > 2000 {
				return fail
			}
			msg.Content = d.Text
		}
	case d.Kind == "vote":
		if d.CaseID <= 0 {
			return fail
		}
		msg.Embeds = []discord.Embed{{Title: d.Title, Description: d.Text}}
		msg.Components = []discord.LayoutComponent{discord.NewActionRow(
			discord.NewDangerButton("同意删除", VoteID(d.CaseID, true)),
			discord.NewSecondaryButton("拒绝删除", VoteID(d.CaseID, false)))}
	case strings.HasPrefix(d.Kind, "edit_card_") || d.Kind == "edit_vote":
		if ch == 0 || d.Message == 0 || d.Message == d.Source.ID || view.Units(d.Text) > 4096 {
			return fail
		}
		update := discord.MessageUpdate{AllowedMentions: quiet}.WithEmbeds(discord.Embed{Title: d.Title, Description: d.Text})
		if d.Kind == "edit_vote" {
			empty := []discord.LayoutComponent{}
			update.Components = &empty
		}
		m, err := w.API.UpdateMessage(ch, d.Message, update, rest.WithCtx(ctx))
		if err != nil {
			return community.Receipt{Outcome: outcome(err)}
		}
		if m == nil || m.ID != d.Message || m.ChannelID != ch {
			return community.Receipt{Outcome: community.Unknown}
		}
		return community.Receipt{Outcome: community.Done, ID: m.ID}
	case d.Kind == "card" || strings.HasPrefix(d.Kind, "reverse_"):
		if d.Text == "" || view.Units(d.Text) > 4096 {
			return fail
		}
		msg.Embeds = []discord.Embed{{Title: d.Title, Description: d.Text}}
	default:
		return fail
	}
	if ch == 0 {
		return fail
	}
	m, err := w.API.CreateMessage(ch, msg, rest.WithCtx(ctx))
	// Only an authoritative unknown-message rejection permits a non-reply fallback.
	var rejected *rest.Error
	if d.Kind == "public" && errors.As(err, &rejected) && rejected.Response != nil && rejected.Response.StatusCode == 404 && rejected.Code == rest.JSONErrorCodeUnknownMessage {
		msg.MessageReference = nil
		m, err = w.API.CreateMessage(ch, msg, rest.WithCtx(ctx))
	}
	if err != nil {
		return community.Receipt{Outcome: outcome(err)}
	}
	if m == nil || m.ID == 0 || m.ChannelID != ch || (m.GuildID != nil && *m.GuildID != d.Guild) {
		return community.Receipt{Outcome: community.Unknown}
	}
	result := community.Receipt{Outcome: community.Done, ID: m.ID}
	if d.Kind == "snapshot" {
		ref := m.MessageReference
		result.Snapshot = len(m.MessageSnapshots) > 0 && ref != nil && ref.Type == discord.MessageReferenceTypeForward && ref.MessageID != nil && *ref.MessageID == d.Source.ID && ref.ChannelID != nil && *ref.ChannelID == d.Source.Channel && (ref.GuildID == nil || *ref.GuildID == d.Source.Guild)
	}
	return result
}
