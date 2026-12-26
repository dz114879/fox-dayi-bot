package fox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/view"
)

// Only inspect the message resolved by the context menu. Do not follow
// references or copy raw text into the response.
func sources(m discord.Message) []catalog.Source {
	var src []catalog.Source
	add := func(label, text string) {
		if strings.TrimSpace(text) != "" {
			src = append(src, catalog.Source{Label: label, Text: text})
		}
	}
	add("正文", m.Content)
	for i, e := range m.Embeds {
		label := fmt.Sprintf("Embed %d", i+1)
		for _, s := range []string{e.Title, e.Description, e.URL} {
			add(label, s)
		}
		for _, f := range e.Fields {
			add(label, f.Name)
			add(label, f.Value)
		}
		if e.Author != nil {
			add(label, e.Author.Name)
			add(label, e.Author.URL)
			add(label, e.Author.IconURL)
		}
		if e.Footer != nil {
			add(label, e.Footer.Text)
			add(label, e.Footer.IconURL)
		}
		for _, media := range []*discord.EmbedResource{e.Image, e.Thumbnail, e.Video} {
			if media != nil {
				add(label, media.URL)
			}
		}
		if e.Audio != nil {
			add(label, e.Audio.URL)
		}
		if e.Provider != nil {
			add(label, e.Provider.Name)
			add(label, e.Provider.URL)
		}
	}
	return src
}

func (a *App) inspect(ctx context.Context, who caller, d discord.MessageCommandInteractionData) reply {
	m := d.TargetMessage()
	if m.ID == 0 || m.ID != d.TargetID() || m.ChannelID != who.channel || m.GuildID != nil && *m.GuildID != who.guild {
		return plain("无法读取目标消息，请检查消息和访问权限。")
	}
	if reason := a.inspections.take(m.ID, a.now(), 30*time.Second); reason != "" {
		return plain(reason)
	}
	src := sources(m)
	images, notes := a.ocr.Scan(ctx, m.Attachments)
	src = append(src, images...)
	if len(src) == 0 {
		if len(notes) > 0 {
			return plain(strings.Join(notes, "\n"))
		}
		return plain("无法读取可核查的文字，请检查消息内容和权限。")
	}
	hits := catalog.Extract(src)
	if len(hits) == 0 {
		return plain(strings.Join(append([]string{"在已读取的内容中未发现地址。"}, notes...), "\n"))
	}
	blocks := make([]view.Block, 0, len(hits)+1)
	if len(notes) > 0 {
		blocks = append(blocks, view.Block{Body: strings.Join(notes, "\n")})
	}
	for _, hit := range hits {
		entry, err := a.store.Lookup(ctx, hit.Host)
		line := "`" + hit.Host + "` · " + strings.Join(hit.Sources, "、")
		switch {
		case errors.Is(err, catalog.ErrMissing):
			line += "\n未知 · 速查表未收录"
		case err != nil:
			return a.dbFeedback(err)
		default:
			line += "\n命中 " + describe(entry)
		}
		blocks = append(blocks, view.Block{Body: line})
	}
	return a.showPages(who, reportPanel, view.Pages(blocks))
}
