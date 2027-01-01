// Package fox handles guild-scoped commands. Only the caller's explicit
// actions can publish a result or send a message to another channel.
package fox

import (
	"context"
	"fmt"
	"net/http/httptrace"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/attachment"
	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/discordapi"
	"fox-dayi-bot/internal/ocr"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/wiki"
)

type App struct {
	// Preview drafts have a dedicated table and can never be claimed by a scheduler.
	PreviewDrafts bool
	jobs          workflows
	report        func(ops.Code, uint64)
	ocr           *ocr.Engine
	fetch         attachment.Fetch
	cfg           *config.Config
	store         *catalog.Store
	wiki          *wiki.Client
	api           rest.Rest
	botID         snowflake.ID
	status        func() (string, time.Duration)
	start         time.Time
	now           func() time.Time

	panels                panels
	searches, inspections cooldowns
}

func New(cfg *config.Config, store *catalog.Store, api rest.Rest, botID snowflake.ID, status func() (string, time.Duration)) *App {
	a := &App{cfg: cfg, fetch: attachment.New(nil), store: store, wiki: wiki.New(cfg.Wiki), api: api, botID: botID, status: status, start: time.Now(), now: time.Now}
	a.jobs = preview(store.DB(), cfg, discordapi.Reader{API: api})
	if cfg.OCR.Enabled {
		a.ocr = ocr.New(cfg.OCR.Queue, a.fetch, ocr.Tesseract(cfg.OCR.Executable))
	}
	return a
}

var quiet = &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}, Roles: []snowflake.ID{}, Users: []snowflake.ID{}}

func (a *App) caller(i discord.Interaction) caller {
	guild, member := i.GuildID(), i.Member()
	if guild == nil || member == nil || i.ApplicationID() != a.botID || i.Channel().MessageChannel == nil || i.Channel().ID() == 0 {
		return caller{}
	}
	if ch, ok := i.Channel().MessageChannel.(discord.GuildChannel); !ok || (ch.GuildID() != 0 && ch.GuildID() != *guild) {
		return caller{}
	}
	tier := a.cfg.Authorize(*guild, member.User.ID, member.RoleIDs)
	return caller{identity{*guild, i.Channel().ID(), member.User.ID}, tier}
}

// Give the outgoing callback 2.5s. Once written, allow the reply to arrive
// later without replaying the request or extending the parent's deadline.
func callbackContext(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	send := time.AfterFunc(2500*time.Millisecond, cancel)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err == nil {
				send.Stop()
			}
		},
	})
	return ctx, func() {
		send.Stop()
		cancel()
	}
}

func respond(ctx context.Context, e *events.InteractionCreate, kind discord.InteractionResponseType, data discord.InteractionResponseData) error {
	ctx, cancel := callbackContext(ctx)
	defer cancel()
	return e.Respond(kind, data, rest.WithCtx(ctx))
}

// An ephemeral panel can update directly when its entire reply is local.
func updatePanel(ctx context.Context, e *events.InteractionCreate, r reply) error {
	return respond(ctx, e, discord.InteractionResponseTypeUpdateMessage, discord.MessageUpdate{
		Content: &r.text, Embeds: &r.embeds, Components: &r.rows, AllowedMentions: quiet,
	})
}

func private(ctx context.Context, e *events.InteractionCreate, text string, rows ...discord.LayoutComponent) error {
	return respond(ctx, e, discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Content: text, Components: rows, Flags: discord.MessageFlagEphemeral, AllowedMentions: quiet,
	})
}

// Handle acknowledges before issuing slow requests or any business writes.
// Failure to acknowledge means no operation is dispatched.
func (a *App) Handle(ctx context.Context, e *events.InteractionCreate) error {
	who := a.caller(e.Interaction)
	if i, ok := e.Interaction.(discord.AutocompleteInteraction); ok {
		return respond(ctx, e, discord.InteractionResponseTypeAutocompleteResult, a.autocomplete(ctx, who, i))
	}
	if who.tier == config.Denied {
		return private(ctx, e, denied)
	}
	member := e.Member()
	principal := community.Principal{Guild: who.guild, User: who.user, Roles: member.RoleIDs, Name: member.User.Username}
	limit := 90 * time.Second
	var run func() reply
	response := discord.InteractionResponseTypeDeferredCreateMessage
	var ack discord.InteractionResponseData = discord.MessageCreate{Flags: discord.MessageFlagEphemeral}
	switch i := e.Interaction.(type) {
	case discord.ApplicationCommandInteraction:
		at := a.now()

		defer a.record(at, nil)
		if i.Data == nil {
			return private(ctx, e, expired)
		}
		if scope := i.Data.GuildID(); scope != nil && *scope != who.guild {
			return private(ctx, e, denied)
		}
		switch d := i.Data.(type) {
		case discord.SlashCommandInteractionData:
			switch d.CommandName() {
			case "快速处罚", "处罚核实", "定时广播":
				if who.tier < config.Trusted || d.CommandName() == "处罚核实" && who.tier != config.Owner {
					return private(ctx, e, denied)
				}
				if d.SubCommandName == nil {
					return private(ctx, e, expired)
				}
				if d.CommandName() == "快速处罚" && *d.SubCommandName == "消息" {
					run = func() reply { return a.linkForm(ctx, who, principal, d, e.ID().String()) }
					break
				}
				if d.CommandName() == "定时广播" && *d.SubCommandName == "创建" {
					ch := d.Channel("频道")
					if ch.GuildID != 0 && ch.GuildID != who.guild {
						return private(ctx, e, denied)
					}
					// Reject a cached command containing the removed thread option.
					if d.String("子区") != "" {
						return private(ctx, e, expired)
					}
					return a.broadcastForm(ctx, e, who, nil, ch.ID)
				}
				run = func() reply { return a.workflowSlash(ctx, who, principal, d) }
			case "ping":
				return a.ping(ctx, e, who)
			case "问题搜索":
				run = func() reply { return a.search(ctx, who, d.String("关键词"), d.Bool("包含作品")) }
			case "说话", "撤回":
				if who.tier != config.Owner {
					return private(ctx, e, denied)
				}
				run = func() reply { return a.ownerMessage(ctx, who, d) }
			case "api速查表":
				if who.tier < config.Trusted {
					return private(ctx, e, denied)
				}
				// A bounded local read can return the final result in the initial response.
				if d.SubCommandName != nil && (*d.SubCommandName == "统计" || *d.SubCommandName == "查询") {
					readCtx, stop := context.WithTimeout(ctx, 250*time.Millisecond)
					r := a.table(readCtx, who, d)
					stop()
					return private(ctx, e, r.text)
				}
				run = func() reply { return a.table(ctx, who, d) }
			}
		case discord.MessageCommandInteractionData:
			if mode := messageMode(d.CommandName()); mode != "" {
				return a.messageForm(ctx, e, who, d, mode)
			}
			if d.CommandName() == "查成分" {
				if who.tier < config.Trusted {
					return private(ctx, e, denied)
				}
				run = func() reply { return a.inspect(ctx, who, d) }
			}
		}
	case discord.ModalSubmitInteraction:
		act, problem := a.panels.resolve(who, i.Data.CustomID, a.now())
		if problem != "" {
			return private(ctx, e, problem)
		}
		if act.operation != "submit" {
			return private(ctx, e, expired)
		}
		run = func() reply { return a.submit(ctx, who, principal, act, i.Data) }
	case discord.ComponentInteraction:
		button, ok := i.Data.(discord.ButtonInteractionData)
		if !ok || i.Message.Author.ID != a.botID || i.Message.ChannelID != who.channel {
			return private(ctx, e, expired)
		}
		ephemeral := i.Message.Flags&discord.MessageFlagEphemeral != 0
		if strings.HasPrefix(button.CustomID(), "foxvote:") {
			if !a.jobs.writes.Moderation || who.tier < config.Trusted || ephemeral {
				return private(ctx, e, denied)
			}
			parts := strings.Split(button.CustomID(), ":")
			if len(parts) != 3 || parts[2] != "yes" && parts[2] != "no" {
				return private(ctx, e, expired)
			}
			id, valid := number(parts[1])
			if !valid {
				return private(ctx, e, expired)
			}
			run = func() reply {
				v, err := a.jobs.mod.Cast(ctx, principal, id, who.channel, i.Message.ID, parts[2] == "yes")
				if err != nil {
					return workflowError(err)
				}
				return plain(v.Description())
			}
			break
		}
		if !ephemeral {
			return private(ctx, e, expired)
		}
		act, problem := a.panels.resolve(who, button.CustomID(), a.now())
		if problem != "" {
			return private(ctx, e, problem)
		}
		switch act.operation {
		case "submit":
			return private(ctx, e, expired)
		case "view":
			if act.panel.kind == confirmPanel {
				return updatePanel(ctx, e, a.confirmation(act.id, act.panel, act.page))
			}
			return updatePanel(ctx, e, broadcastPage(act))
		case "linkForm":
			if !a.panels.consume(act.id) {
				return private(ctx, e, expired)
			}
			return a.penaltyForm(ctx, e, who, *act.panel.draft)
		case "cfg":
			s := *act.panel.draft.settings
			if cmd := s.buttons[act.page]; cmd.modal {
				if !a.panels.consume(act.id) {
					return private(ctx, e, expired)
				}
				return a.settingForm(ctx, e, who, s, cmd)
			}
		case "new":
			return a.broadcastForm(ctx, e, who, nil, 0)
		case "edit":
			return a.broadcastForm(ctx, e, who, &act.panel.draft.job, 0)
		}
		if act.operation == "confirm" && act.panel.draft.kind == "recallJob" {
			// Reserve time for acknowledgment, pausing and the final receipt.
			limit = recallBudget(len(act.panel.draft.recall)) + 30*time.Second
		}
		if act.operation != "share" {
			response = discord.InteractionResponseTypeDeferredUpdateMessage
			ack = nil
		}
		run = func() reply {
			if act.panel.draft != nil && act.operation != "close" {
				return a.workflowButton(ctx, who, principal, act)
			}
			return a.button(ctx, who, act)
		}
	}
	if run == nil {
		return private(ctx, e, expired)
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	if err := respond(ctx, e, response, ack); err != nil {
		if response != discord.InteractionResponseTypeDeferredCreateMessage || !a.confirmDeferred(ctx, e, err) {
			return err
		}
	}
	result := run()
	if result.rows == nil {
		result.rows = []discord.LayoutComponent{}
	}
	if result.embeds == nil {
		result.embeds = []discord.Embed{}
	}
	_, err := a.api.UpdateInteractionResponse(a.botID, e.Token(), discord.MessageUpdate{Embeds: &result.embeds,
		Files: result.files, Content: &result.text, Components: &result.rows, AllowedMentions: quiet,
	}, rest.WithCtx(ctx))
	return err
}

func (a *App) search(ctx context.Context, who caller, q string, works bool) reply {
	if strings.TrimSpace(q) == "" {
		return plain(wiki.ErrEmpty.Error())
	}
	var period time.Duration
	switch who.tier {
	case config.User:
		period = 30 * time.Second
	case config.Trusted:
		period = 10 * time.Second
	}
	if reason := a.searches.take(who.user, a.now(), period); reason != "" {
		return plain(reason)
	}
	pages, err := a.wiki.Search(ctx, q, works)
	if err != nil {
		return plain(err.Error())
	}
	if len(pages) == 0 {
		return plain("Wiki 里没有找到相关内容，换个关键词试试。")
	}
	return a.showPages(who, wikiPanel, pages)
}

func (a *App) button(ctx context.Context, who caller, act action) reply {
	s := act.panel
	switch act.operation {
	case "page":
		if s.kind == searchPanel {
			return a.searchTable(ctx, who, s.query, act.id, act.page)
		}
		return pageReply(act.id, s, act.page, who.tier)
	case "close":
		if !a.panels.consume(act.id) {
			return plain(expired)
		}
		if s.kind == importPanel {
			return plain("已取消导入，名单保持原样。")
		}
		if s.kind == deletePanel {
			return plain("已取消删除，名单保持原样。")
		}
		return plain("已关闭。")
	case "share":
		msg, err := a.api.CreateMessage(who.channel, discord.MessageCreate{
			Content: "**Wiki 搜索结果**\n\n" + s.pages[act.page], AllowedMentions: quiet,
		}, rest.WithCtx(ctx))
		if err != nil || msg == nil || msg.ID == 0 {
			return plain("公开发送未获确认，请先查看当前频道。")
		}
		return plain("本页已发送到当前频道。")
	case "keepAll", "replaceAll", "manual", "pickOld", "pickNew", "review":
		return a.resolveImport(who, act)
	case "import":
		changes := make([]bool, len(s.decisions))
		replaced := 0
		for i, v := range s.decisions {
			switch v {
			case keepOld:
			case takeNew:
				changes[i] = true
				replaced++
			default:
				return plain("请先选择所有冲突的保留结论。")
			}
		}
		if !a.panels.consume(act.id) {
			return plain(expired)
		}
		if err := a.store.ApplyResolved(ctx, actor(who), *s.batch, changes); err != nil {
			return a.dbFeedback(err)
		}
		if len(changes) > 0 {
			return plain(fmt.Sprintf("已新增 %d 条全服规则，使用新结论 %d 条，保留旧结论 %d 条。", len(s.batch.Add), replaced, len(changes)-replaced))
		}
		return plain(fmt.Sprintf("已新增 %d 条全服规则。", len(s.batch.Add)))
	case "delete":
		if !a.panels.consume(act.id) {
			return plain(expired)
		}
		if err := a.store.Remove(ctx, actor(who), s.entry); err != nil {
			return a.dbFeedback(err)
		}
		return plain("已从全服速查表删除 `" + s.entry.Host + "`。")
	}
	return plain(expired)
}

func (a *App) SetReporter(f func(ops.Code, uint64)) {
	a.report = f
	if a.ocr != nil {
		a.ocr.Alert = func(string) { a.Failure(ops.OCR, 0) }
	}
}

func (a *App) Failure(code ops.Code, id uint64) {
	at := a.now()

	a.record(at, &code)
	if a.report != nil {
		a.report(code, id)
	}
}

func (a *App) record(at time.Time, problem *ops.Code) {
	if a.store != nil {
		if err := ops.Record(a.store.DB(), at, problem); err != nil && a.report != nil {
			// Report directly so a failed metrics write cannot recurse.
			a.report(ops.Database, 0)
		}
	}
}
