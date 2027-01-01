package fox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/discordapi"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/view"
	"fox-dayi-bot/templates"
)

type draft struct {
	settings           *settings
	page, last, filter int
	filters            []string
	selections         []int64
	kind               string
	linked             bool
	request            moderation.Request
	review             moderation.Action
	user               community.ID
	id                 int64
	exemptions         map[int64]string
	approval           bool
	why                string
	job                broadcast.Job
	jobList            []broadcast.Job
	query              string
	previews           []previewDraft
	recall             []broadcast.Record
}

// disgo v0.21 emits disabled on selects even though modal labels forbid it.
type modalMenu struct{ discord.LabelSubComponent }

func (m modalMenu) MarshalJSON() ([]byte, error) {
	b, err := json.Marshal(m.LabelSubComponent)
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	if err = json.Unmarshal(b, &obj); err != nil {
		return nil, err
	}
	delete(obj, "disabled")
	return json.Marshal(obj)
}

func messageMode(name string) moderation.Mode {
	switch name {
	case "愉悦送走":
		return moderation.Normal
	case "远距送走":
		return moderation.Remote
	case "预约送走":
		return moderation.Appointment
	}
	return ""
}
func (a *App) messageForm(ctx context.Context, e *events.InteractionCreate, who caller, d discord.MessageCommandInteractionData, mode moderation.Mode) error {
	if who.tier < config.Trusted {
		return private(ctx, e, denied)
	}
	m := d.TargetMessage()
	if m.ID == 0 || m.ID != d.TargetID() || m.ChannelID != who.channel || m.GuildID != nil && *m.GuildID != who.guild || m.Author.ID == 0 {
		return private(ctx, e, "请检查目标消息和读取权限。")
	}
	if m.Author.Bot || m.Author.ID == a.botID {
		return private(ctx, e, "请选择社区成员发送的消息。")
	}
	r := moderation.Request{Mode: mode, Nonce: e.ID().String(), Source: discordapi.Source(m, who.guild)}
	p := community.Principal{Guild: who.guild, User: who.user, Roles: e.Member().RoleIDs}
	c, err := a.jobs.mod.Occupied(ctx, p, r.Source.Author)
	if err != nil {
		return private(ctx, e, workflowError(err).text)
	}
	if c.ID != 0 {
		// A modal cannot follow a deferred response. Only the conflict path needs REST before disclosure.
		if err := respond(ctx, e, discord.InteractionResponseTypeDeferredCreateMessage, discord.MessageCreate{Flags: discord.MessageFlagEphemeral}); err != nil {
			return err
		}
		result := plain("请核对源频道读取权限。")
		if community.CheckSourceAccess(ctx, a.cfg, a.jobs.source, p, a.botID, who.guild, who.channel) == nil {
			result = a.conflict(who, p, c)
		}
		_, err = a.api.UpdateInteractionResponse(a.botID, e.Token(), discord.MessageUpdate{Content: &result.text, Components: &result.rows, AllowedMentions: quiet}, rest.WithCtx(ctx))
		return err
	}
	return a.penaltyForm(ctx, e, who, draft{kind: "punish", request: r})
}

const invalidSource = "请确认消息作者为社区成员，且你和 Fox 都能读取源频道及历史消息。语音频道还需连接权限，私有子区需已加入或有管理子区权限。"

// Reading a link requires several Discord requests. Defer the slash response,
// then open the modal from a fresh button interaction after checking access.
func (a *App) linkForm(ctx context.Context, who caller, p community.Principal, data discord.SlashCommandInteractionData, nonce string) reply {
	source, ok := community.ParseMessageLink(data.String("链接"))
	if !ok || source.Guild != who.guild {
		return plain("请使用当前服务器内的完整消息链接。")
	}
	mode := moderation.Normal
	switch data.String("方式") {
	case "远距":
		mode = moderation.Remote
	case "普通":
	default:
		return plain(expired)
	}
	d := draft{kind: "punish", linked: true, request: moderation.Request{Mode: mode, Nonce: nonce, Source: source}}
	if problem, ok := a.checkPenaltySource(ctx, who, p, &d); !ok {
		return problem
	}
	s := d.request.Source
	id := a.panels.add(who, panel{kind: linkedPanel, draft: &d}, a.now())
	if id == "" {
		return plain(busy)
	}
	return card(data.String("方式")+"送走 · "+a.jobs.label("punish"), person(s.Name, s.Author)+"\n"+s.Link(),
		discord.NewActionRow(discord.NewPrimaryButton("填写处罚表单", buttonID(id, "linkForm", 0)), discord.NewSecondaryButton("关闭", buttonID(id, "close", 0))))
}
func (a *App) modal(ctx context.Context, e *events.InteractionCreate, who caller, d draft, m discord.ModalCreate) error {
	if who.tier < config.Trusted {
		return private(ctx, e, denied)
	}
	id := a.panels.add(who, panel{kind: formPanel, draft: &d}, a.now())
	if id == "" {
		return private(ctx, e, busy)
	}
	m.CustomID = buttonID(id, "submit", 0)
	err := respond(ctx, e, discord.InteractionResponseTypeModal, m)
	if err != nil {
		a.panels.consume(id)
	}
	return err
}
func (a *App) penaltyForm(ctx context.Context, e *events.InteractionCreate, who caller, d draft) error {
	cfg, err := a.jobs.mod.NoticeCatalog(ctx)
	if err != nil {
		return private(ctx, e, "处罚文案不可用，请先完成初始化。")
	}
	d.request.Revision = cfg.Revision
	reasons := discord.NewStringSelectMenu("reason", "请选择原因").WithRequired(true).WithMinValues(1).WithMaxValues(1)
	for _, r := range cfg.Reasons {
		if !r.Disabled {
			reasons.Options = append(reasons.Options, discord.NewStringSelectMenuOption(r.Name, r.ID).WithDefault(r.ID == cfg.Default))
		}
	}
	essays := discord.NewStringSelectMenu("essay", "请选择小作文", discord.NewStringSelectMenuOption("自动匹配处罚原因", "auto").WithDefault(true)).WithRequired(true).WithMinValues(1).WithMaxValues(1)
	for _, t := range cfg.Essays {
		if !t.Disabled {
			essays.Options = append(essays.Options, discord.NewStringSelectMenuOption(t.Name, t.ID))
		}
	}
	name := map[moderation.Mode]string{moderation.Normal: "愉悦送走", moderation.Remote: "远距送走", moderation.Appointment: "预约送走"}[d.request.Mode]
	m := discord.NewModalCreate("", name+" · "+a.jobs.label("punish")).
		AddLabel("处罚原因", modalMenu{reasons}).
		AddLabel("自定义原因（选择自定义时填写）", discord.NewParagraphTextInput("custom").WithRequired(false).WithMaxLength(500)).
		AddLabel("私信小作文", modalMenu{essays}).AddLabel("计作", modalMenu{discord.NewStringSelectMenu("weight", "选择计次", discord.NewStringSelectMenuOption("1 次", "1").WithDefault(true), discord.NewStringSelectMenuOption("2 次", "2")).WithRequired(true).WithMinValues(1).WithMaxValues(1)})
	if d.request.Mode == moderation.Appointment {
		m = m.AddLabel("延迟时间", discord.NewShortTextInput("delay").WithRequired(true).WithPlaceholder("1m～120m，或 1h、2h").WithMaxLength(4))
	}
	return a.modal(ctx, e, who, d, m)
}
func (a *App) ask(who caller, d draft, pages ...string) reply {
	if (d.kind == "punish" || d.kind == "revoke") && len(pages) == 1 {
		pages = templates.Split(pages[0], 4000)
	}
	s := panel{kind: confirmPanel, draft: &d, pages: pages, ownerOnly: d.job.Author != 0 && d.job.Author != who.user}
	id := a.panels.add(who, s, a.now())
	if id == "" {
		return plain(busy)
	}
	return a.confirmation(id, s, 0)
}

func (a *App) confirmation(id string, s panel, index int) reply {
	d := s.draft
	label := "确认预览"
	if a.jobs.enabled(d.kind) {
		label = "确认执行"
	}
	if d.kind == "discardDraft" {
		label = "确认删除草稿"
	}
	back := "取消"
	if d.kind == "recallJob" && a.jobs.enabled(d.kind) {
		label = "确认撤回并暂停"
		if d.job.Status != "active" {
			label = "确认撤回消息"
		}
	}
	if d.kind == "cancelJob" || d.kind == "deleteJob" {
		back = "保留任务"
		if a.jobs.enabled(d.kind) {
			label = "确认取消广播"
			if d.kind == "deleteJob" {
				label = "确认删除广播"
			}
		}
	}
	var buttons []discord.ActionRowSubComponent
	if len(s.pages) > 1 {
		buttons = pageButtons(id, "view", index, len(s.pages))
	}
	buttons = append(buttons, discord.NewDangerButton(label, buttonID(id, "confirm", 0)), discord.NewSecondaryButton(back, buttonID(id, "close", 0)))
	if d.kind == "punish" || d.kind == "revoke" || d.kind == "cancelAll" {
		return card(a.jobs.label(d.kind)+" · 请核对", s.pages[index], discord.NewActionRow(buttons...))
	}
	return reply{text: "**" + a.jobs.label(d.kind) + " · 请核对**\n" + view.Clip(s.pages[index], 1750), rows: []discord.LayoutComponent{discord.NewActionRow(buttons...)}}
}
func (a *App) verifyMessage(ctx context.Context, p community.Principal, d *draft) bool {
	s := d.request.Source
	if !d.linked {
		return !s.Bot && s.Author != 0 && s.Author != a.botID &&
			community.CheckSourceAccess(ctx, a.cfg, a.jobs.source, p, a.botID, s.Guild, s.Channel) == nil
	}
	m, err := community.ReadSource(ctx, a.cfg, a.jobs.source, p, a.botID, s.Guild, s.Channel, s.ID)
	if err != nil || s.Author != 0 && m.Author != s.Author {
		return false
	}
	d.request.Source = m
	return true
}

// Check access before disclosing another operator's appointment. This is
// a preview check; Start still acquires the target atomically.
func (a *App) checkPenaltySource(ctx context.Context, who caller, p community.Principal, d *draft) (reply, bool) {
	if !a.verifyMessage(ctx, p, d) {
		return plain(invalidSource), false
	}
	c, err := a.jobs.mod.Occupied(ctx, p, d.request.Source.Author)
	if err != nil {
		return workflowError(err), false
	}
	if c.ID != 0 {
		return a.conflict(who, p, c), false
	}
	return reply{}, true
}

func (a *App) submit(ctx context.Context, who caller, p community.Principal, act action, data discord.ModalSubmitInteractionData) reply {
	if who.tier < config.Trusted || !a.panels.consume(act.id) {
		return plain(expired)
	}
	d := *act.panel.draft
	if d.settings != nil {
		return a.submitSetting(ctx, who, *d.settings, data)
	}
	if d.kind == "broadcast" {
		return a.submitBroadcast(ctx, who, p, d, data)
	}
	if d.kind != "punish" {
		return plain(expired)
	}
	choices := data.StringValues("reason")
	if len(choices) != 1 {
		return plain("请选择一个处理原因。")
	}
	weight := data.StringValues("weight")
	if len(weight) != 1 || weight[0] != "1" && weight[0] != "2" {
		return plain("请选择计作 1 次或 2 次。")
	}
	d.request.Weight = int(weight[0][0] - '0')
	d.request.ReasonKey = choices[0]
	d.request.Custom = data.Text("custom")
	d.request.Actor = p
	essays := data.StringValues("essay")
	if len(essays) != 1 {
		return plain("请选择一篇小作文或自动匹配。")
	}
	d.request.Essay = essays[0]
	cfg, err := a.jobs.mod.NoticeCatalog(ctx)
	if err != nil || cfg.Revision != d.request.Revision {
		return plain("文案已变化或不可用，请重新打开表单。")
	}
	d.request.Choice, err = cfg.Resolve(d.request.ReasonKey, d.request.Custom, d.request.Essay)
	if err != nil {
		return plain("请选择有效的原因和正文：" + err.Error())
	}
	if d.request.Mode == moderation.Appointment {
		d.request.Delay = strings.TrimSpace(data.Text("delay"))
		if _, err := moderation.Delay(d.request.Delay); err != nil {
			return plain(err.Error())
		}
	}
	if problem, ok := a.checkPenaltySource(ctx, who, p, &d); !ok {
		return problem
	}
	if d.request.Mode == moderation.Normal {
		return a.ask(who, d, a.plan(ctx, d.request))
	}
	return a.perform(ctx, who, p, d)
}
func (a *App) plan(ctx context.Context, r moderation.Request) string {
	reason := r.Choice.Reason
	var text strings.Builder
	fmt.Fprintf(&text, "目标 · %s\n原因 · %s\n私信小作文 · %s\n计作 · %d 次\n来源 · %s", person(r.Source.Name, r.Source.Author), view.Text(reason, 500), r.Choice.Name, r.Weight, r.Source.Link())
	if r.Delay != "" {
		fmt.Fprintf(&text, "\n预约延迟 · %s", r.Delay)
	}
	for _, g := range community.Scopes(a.cfg, r.Source.Guild) {
		c := moderation.Case{}
		c.Notice.Labels = a.jobs.mod.DisplayNames(ctx, g.Guild)
		fmt.Fprintf(&text, "\n%s · 候选身份组 %s", c.GuildLabel(g.Guild), roleLabels(c, g.Roles))
	}
	return text.String()
}
func (a *App) perform(ctx context.Context, who caller, p community.Principal, d draft) reply {
	r := d.request
	r.Actor = p
	if r.Mode == moderation.Normal {
		r.ConfirmedBy = p.User
	}
	if !a.jobs.writes.Moderation {
		return a.jobs.stop(a.plan(ctx, r))
	}
	report, err := a.jobs.mod.Start(ctx, r)
	if errors.Is(err, moderation.ErrLocked) {
		if c, err := a.jobs.mod.Occupied(ctx, p, r.Source.Author); err == nil && c.ID != 0 {
			return a.conflict(who, p, c)
		}
	}
	if err != nil && report.ID == 0 {
		return workflowError(err)
	}
	cancel := int64(0)
	if report.Case.CanCancel(p, a.cfg) {
		cancel = report.Case.ID
	}
	return a.receipt(who, report, err, cancel)
}

func (a *App) conflict(who caller, p community.Principal, c moderation.Case) reply {
	if c.Phase != "waiting" {
		return plain("现在不能预约或直接执行答题处罚。当前状态：" + moderation.PhaseText(c.Phase) + "。")
	}
	r := plain(fmt.Sprintf("现在不能预约或直接执行答题处罚。原因：该用户已被预约送走。\n\n预约编号：**#%d**；由 <@%d> 预约；预计执行时间：<t:%d:F>（<t:%d:R>）", c.ID, c.Actor, c.DueMS/1000, c.DueMS/1000))
	if !c.CanCancel(p, a.cfg) {
		return r
	}
	id := a.panels.add(who, panel{kind: recordPanel, draft: &draft{}, cancel: c.ID}, a.now())
	if id != "" {
		r.rows = append(r.rows, discord.NewActionRow(discord.NewDangerButton("取消预约", buttonID(id, "cancelOne", 0))))
	} else {
		r.text += "\n" + busy
	}
	return r
}
func (a *App) cancelOne(ctx context.Context, who caller, p community.Principal, id int64) reply {
	r, err := a.jobs.mod.Detail(ctx, p, id)
	if err != nil {
		return workflowError(err)
	}
	if !r.CanCancel(p, a.cfg) {
		return plain("找不到可取消的预约。")
	}
	r.Notice.Labels = a.jobs.mod.DisplayNames(ctx, r.Source.Guild)
	return a.ask(who, draft{kind: "cancel", id: id}, fmt.Sprintf("取消预约 #%d · 目标 %s · 预约人 %s · 来源 %s · <t:%d:F>，并清理管理卡片和快照。", id, caseUser(r.Case, r.Source.Author), caseUser(r.Case, r.Actor), r.GuildLabel(r.Source.Guild), r.DueMS/1000))
}
