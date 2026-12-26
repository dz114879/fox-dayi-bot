package fox

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/view"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
)

// Forum and media parents cannot receive a normal message. Use their post ID.
var broadcastChannelTypes = []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews, discord.ChannelTypeGuildVoice, discord.ChannelTypeGuildStageVoice}

const broadcastTimeLayout = "2006-01-02 15:04"

func (a *App) broadcastForm(ctx context.Context, e *events.InteractionCreate, who caller, existing *broadcast.Job, selected community.ID) error {
	name, mode := "新增广播", a.jobs.label("broadcast")
	var body, when string
	item := draft{kind: "broadcast"}
	if existing != nil {
		name, item.job, body = "编辑广播", *existing, existing.Body
		if existing.Period > 0 {
			when = strconv.FormatInt(int64(existing.Period/time.Minute), 10)
		} else {
			when = existing.At.In(ops.Beijing).Format(broadcastTimeLayout)
		}
	} else if a.PreviewDrafts && !a.jobs.writes.Broadcast {
		name = "保存广播草稿"
	}
	m := discord.NewModalCreate("", name+" · "+mode)
	if existing != nil {
		m = m.AddLabel("现有目标 ID（多个用逗号分隔）", discord.NewParagraphTextInput("targets").WithRequired(true).WithMaxLength(2400).WithValue(idList(existing.Targets)))
	} else {
		menu := discord.NewChannelSelectMenu("channels", "可多选，留空时使用下方 ID").WithChannelTypes(broadcastChannelTypes...).WithRequired(false).WithMinValues(0).WithMaxValues(25)
		if selected != 0 {
			menu = menu.SetDefaultValues(selected)
		}
		m = m.AddLabel("目标频道（另选频道时忽略未改的默认 ID）", modalMenu{menu}).
			AddLabel("频道或子区 ID（修改后与所选频道合并）", discord.NewParagraphTextInput("targets").WithRequired(false).WithMaxLength(2400).WithPlaceholder("多个 ID 用逗号分隔").WithValue(who.channel.String()))
	}
	m = m.AddLabel("广播正文", discord.NewParagraphTextInput("body").WithRequired(true).WithMaxLength(1900).WithValue(body)).
		AddLabel("定点单次（北京时间）或循环间隔（分钟）", discord.NewShortTextInput("when").WithRequired(true).WithMaxLength(16).WithPlaceholder("例如 2027-01-02 09:30 或 30").WithValue(when))
	if existing == nil {
		first := discord.NewStringSelectMenu("first", "默认立即首发",
			discord.NewStringSelectMenuOption("立即首发", "now").WithDefault(true),
			discord.NewStringSelectMenuOption("先等一个周期", "wait")).WithRequired(false).WithMinValues(0).WithMaxValues(1)
		m = m.AddLabel("循环首发时间（定点单次忽略此项）", modalMenu{first})
	}
	return a.modal(ctx, e, who, item, m)
}

func parseSpec(data discord.ModalSubmitInteractionData, who caller, now time.Time, d draft) (broadcast.Spec, error) {
	create := d.job.ID == 0
	spec := broadcast.Spec{Body: strings.TrimSpace(data.Text("body"))}
	raw := strings.TrimSpace(data.Text("targets"))
	if channels, ok := data.ChannelSelectMenu("channels"); ok && len(channels.Values) > 0 {
		if !create || len(channels.Values) > 25 {
			return spec, fmt.Errorf("请重新选择目标频道")
		}
		for _, id := range channels.Values {
			if id == 0 || slices.Contains(spec.Targets, id) {
				return spec, fmt.Errorf("请填写有效且互不重复的频道或子区 ID")
			}
			spec.Targets = append(spec.Targets, id)
		}
		// An unchanged default must never add a second recipient implicitly.
		if raw == who.channel.String() {
			raw = ""
		}
	}
	for _, field := range strings.FieldsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune("、,，", r) }) {
		id, err := config.ID(field)
		if err != nil {
			return spec, fmt.Errorf("请填写有效的频道或子区 ID，多个 ID 用逗号分隔")
		}
		if !slices.Contains(spec.Targets, id) {
			spec.Targets = append(spec.Targets, id)
		}
	}
	if len(spec.Targets) == 0 || len(spec.Targets) > 100 {
		return spec, fmt.Errorf("请选频道或填写频道、子区 ID，共需 1 至 100 个目标")
	}
	when := strings.TrimSpace(data.Text("when"))
	if minutes, ok := number(when); ok && minutes <= int64((1<<63-1)/time.Minute) {
		spec.Period = time.Duration(minutes) * time.Minute
		if create {
			first := data.StringValues("first")
			if len(first) > 1 || len(first) == 1 && first[0] != "now" && first[0] != "wait" {
				return spec, fmt.Errorf("请重新选择循环首发时间")
			}
			spec.First = len(first) == 0 || first[0] == "now"
		}
	} else {
		at, err := time.ParseInLocation(broadcastTimeLayout, when, ops.Beijing)
		if err != nil || at.Format(broadcastTimeLayout) != when {
			return spec, fmt.Errorf("请填写北京时间（例如 2027-01-02 09:30）或正整数分钟（例如 30）")
		}
		spec.At = at
	}
	return spec, broadcast.Validate(spec, who.tier, now)
}

func timing(s broadcast.Spec) string {
	if s.Period > 0 {
		when := fmt.Sprintf("每 %d 分钟", int(s.Period/time.Minute))
		if s.First {
			when += " · 立即首发"
		} else if s.At.IsZero() {
			when += " · 先等一个周期"
		}
		return when
	}
	return "单次 · " + dayTime(s.At.UnixMilli()) + "（北京时间）"
}
func (a *App) submitBroadcast(ctx context.Context, who caller, p community.Principal, d draft, data discord.ModalSubmitInteractionData) reply {
	spec, err := parseSpec(data, who, a.now(), d)
	if err != nil {
		return plain(err.Error())
	}
	bc := a.jobs.bc
	if !a.jobs.writes.Broadcast {
		allowed, err := bc.Allowed(ctx, p)
		if err != nil {
			return workflowError(err)
		}
		for _, ch := range spec.Targets {
			target, err := a.jobs.source.Channel(ctx, ch)
			if err != nil || target.Guild != who.guild || target.ID != ch || target.Missing {
				return plain("请检查所有目标是否都是本服可用的频道或子区。")
			}
		}
		extra := ""
		if who.tier != config.Owner && slices.ContainsFunc(spec.Targets, func(ch community.ID) bool { return !slices.Contains(allowed, ch) }) {
			extra = "\n注意，部分目标尚未加入本服白名单。"
		}
		if a.PreviewDrafts {
			return a.saveDraft(ctx, who, spec, extra)
		}
		return a.jobs.stop(fmt.Sprintf("目标 · %s\n时间 · %s\n正文 · %s%s", view.Clip(idList(spec.Targets), 500), timing(spec), view.Text(spec.Body, 650), extra))
	}
	if d.job.ID != 0 {
		if err := a.changePlan(ctx, p, d.job, "edit", spec); err != nil {
			return workflowError(err)
		}
		return a.broadcastDetail(ctx, who, p, d.job.ID)
	}
	created, err := bc.Create(ctx, p, spec)
	if err != nil {
		if created.ID > 0 {
			return plain(fmt.Sprintf("广播 #%d 已保存，首发结果请用 /定时广播 投递 核对。后续按原计划运行，请勿重复创建。", created.ID))
		}
		return workflowError(err)
	}
	return a.broadcastDetail(ctx, who, p, created.ID)
}
func (a *App) broadcastSlash(ctx context.Context, who caller, p community.Principal, d discord.SlashCommandInteractionData) reply {
	switch *d.SubCommandName {
	case "取消":
		raw := strings.TrimSpace(d.String("编号"))
		id, ok := number(strings.TrimPrefix(raw, "#"))
		if !ok {
			if raw == "" {
				return plain("请选择要取消的广播编号。")
			}
			matches, err := a.jobs.bc.Cancellable(ctx, p, raw)
			if err != nil {
				return workflowError(err)
			}
			if len(matches) == 0 {
				return plain("没有找到可取消的广播，请核对任务编号或正文。")
			}
			if len(matches) > 1 {
				return plain("匹配到多条广播，请在编号框的候选列表里选择其中一条。")
			}
			id = matches[0].ID
		}
		return a.askCancelBroadcast(ctx, who, p, id)
	case "投递":
		id, ok := number(d.String("编号"))
		if !ok {
			return plain("请填写有效广播编号。")
		}
		return a.broadcastRecords(ctx, who, p, id, d.String("早于"))
	case "面板":
		return a.broadcastList(ctx, who, p, strings.TrimSpace(d.String("搜索")), 0)
	case "白名单":
		op := d.String("操作")
		if op == "查看" {
			list, err := a.jobs.bc.Allowed(ctx, p)
			if err != nil {
				return workflowError(err)
			}
			var blocks []view.Block
			for _, ch := range list {
				blocks = append(blocks, view.Block{Body: ch.String()})
			}
			return a.privatePages(who, "本服广播白名单", blocks)
		}
		if who.tier != config.Owner {
			return plain(denied)
		}
		id, err := config.ID(d.String("目标"))
		if err != nil || op != "添加" && op != "移除" {
			return plain("请填写有效频道或子区 ID。")
		}
		return a.ask(who, draft{kind: "allow", user: id, approval: op == "添加"}, fmt.Sprintf("本服广播白名单 · %s频道 %d", op, id))
	case "状态":
		id, ok := number(d.String("编号"))
		if !ok {
			return plain("请填写有效广播编号。")
		}
		return a.broadcastDetail(ctx, who, p, id)
	}
	return plain(expired)
}
func broadcastState(s string) string {
	return map[string]string{"active": "运行中", "paused": "已暂停", "ended": "已结束", "deleted": "已删除"}[s]
}
func (a *App) broadcastList(ctx context.Context, who caller, p community.Principal, q string, page int) reply {
	list, more, err := a.jobs.bc.List(ctx, p, q, page)
	if err != nil {
		return workflowError(err)
	}
	item := draft{query: q, jobList: list}
	if a.PreviewDrafts {
		saved, hasMore, problem := a.listDrafts(ctx, who, q, page)
		if problem != nil {
			return a.dbFeedback(problem)
		}
		item.previews = saved
		more = more || hasMore
	}
	id := a.panels.add(who, panel{kind: broadcastPanel, draft: &item}, a.now())
	if id == "" {
		return plain(busy)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "**本服广播 · 第 %d 页 · %s**", page+1, a.jobs.label("broadcast"))
	if q != "" {
		fmt.Fprintf(&text, "\n搜索广播正文或创建者 · %s", view.Text(q, 120))
	}
	if len(list) == 0 && len(item.previews) == 0 {
		text.WriteString("\n暂无匹配的广播任务。")
	}
	var buttons []discord.ActionRowSubComponent
	for i, j := range list {
		fmt.Fprintf(&text, "\n\n**#%d · %s**　%s\n%s · %s · %d 个目标", j.ID, broadcastState(j.Status), view.Text(j.Body, 90), nameID(j.Signature, j.Author), timing(j.Spec), len(j.Targets))
		buttons = append(buttons, discord.NewSecondaryButton(fmt.Sprintf("详情 #%d", j.ID), buttonID(id, "open", i)))
	}
	rows := []discord.LayoutComponent{}
	if len(buttons) > 0 {
		rows = append(rows, discord.NewActionRow(buttons...))
	}
	if len(item.previews) > 0 {
		var drafts []discord.ActionRowSubComponent
		text.WriteString("\n\n**我的私密草稿 · 仅预览，不投递**")
		for i, saved := range item.previews {
			fmt.Fprintf(&text, "\nD%d · %s · %s", saved.ID, saved.When, view.Text(saved.Body, 65))
			drafts = append(drafts, discord.NewSecondaryButton(fmt.Sprintf("草稿 D%d", saved.ID), buttonID(id, "draft", i)))
		}
		rows = append(rows, discord.NewActionRow(drafts...))
	}
	rows = append(rows, discord.NewActionRow(
		discord.NewSecondaryButton("上一页", buttonID(id, "jobs", max(0, page-1))).WithDisabled(page == 0),
		discord.NewSecondaryButton("下一页", buttonID(id, "jobs", page+1)).WithDisabled(!more),
		discord.NewSecondaryButton("刷新", buttonID(id, "refresh", page)),
		discord.NewPrimaryButton("新增", buttonID(id, "new", 0)),
		discord.NewSecondaryButton("关闭", buttonID(id, "close", 0))))
	return reply{text: view.Clip(text.String(), 1950), rows: rows}
}

// Show the channel and its copyable ID. A page of 30 targets leaves enough
// room for the complete recall warning even with 20-digit snowflakes.
func targetPages(ids []community.ID) []string {
	var pages []string
	for part := range slices.Chunk(ids, 30) {
		var page strings.Builder
		for _, id := range part {
			fmt.Fprintf(&page, "\n<#%d> · `%d`", id, id)
		}
		pages = append(pages, page.String())
	}
	return pages
}

func broadcastPage(act action) reply {
	s := act.panel
	buttons := pageButtons(act.id, "view", act.page, len(s.pages))
	buttons = append(buttons, discord.NewSecondaryButton("返回详情", buttonID(act.id, "back", 0)), discord.NewSecondaryButton("关闭", buttonID(act.id, "close", 0)))
	return reply{text: fmt.Sprintf("**广播 #%d** · %d / %d\n%s", s.draft.job.ID, act.page+1, len(s.pages), s.pages[act.page]), rows: []discord.LayoutComponent{discord.NewActionRow(buttons...)}}
}

func (a *App) broadcastDetail(ctx context.Context, who caller, p community.Principal, id int64) reply {
	j, err := a.jobs.bc.Get(ctx, p, id)
	if err != nil {
		return workflowError(err)
	}
	counts, err := a.jobs.bc.Stats(ctx, p, id)
	if err != nil {
		return workflowError(err)
	}
	pages := []string{"**完整正文**\n\n" + j.Body}
	for _, list := range targetPages(j.Targets) {
		pages = append(pages, fmt.Sprintf("**目标 · 共 %d 个**%s", len(j.Targets), list))
	}
	key := a.panels.add(who, panel{kind: detailsPanel, draft: &draft{job: j}, pages: pages, ownerOnly: j.Author != who.user}, a.now())
	if key == "" {
		return plain(busy)
	}
	plan := timing(j.Spec)
	if j.Period > 0 {
		plan += " · 计划 " + dayTime(j.At.UnixMilli())
	}
	text := fmt.Sprintf("**广播 #%d · %s · %s**\n创建者 %s\n目标 %s\n%s\n投递成功 %d · 失败 %d · 未知 %d\n\n%s", j.ID, broadcastState(j.Status), a.jobs.label("broadcast"), nameID(j.Signature, j.Author), view.Clip(idList(j.Targets), 500), plan, counts.Done, counts.Failed, counts.Unknown, view.Text(j.Body, 950))
	var buttons []discord.ActionRowSubComponent
	if j.Status == "active" {
		buttons = append(buttons, discord.NewPrimaryButton("暂停", buttonID(key, "pause", 0)))
		if a.jobs.writes.Broadcast {
			buttons = append(buttons, discord.NewPrimaryButton("立即发送", buttonID(key, "sendNow", 0)))
		}
	}
	if j.Status == "paused" {
		buttons = append(buttons, discord.NewPrimaryButton("恢复", buttonID(key, "resume", 0)))
	}
	if j.Status != "ended" {
		buttons = append(buttons, discord.NewSecondaryButton("编辑", buttonID(key, "edit", 0)))
	}
	if counts.Done > 0 {
		buttons = append(buttons, discord.NewDangerButton("撤回广播消息", buttonID(key, "recallJob", 0)))
	}
	if j.Status != "ended" {
		buttons = append(buttons, discord.NewSecondaryButton("取消广播", buttonID(key, "cancelJob", 0)))
	}
	var rows []discord.LayoutComponent
	if len(buttons) > 0 {
		rows = append(rows, discord.NewActionRow(buttons...))
	}
	rows = append(rows, discord.NewActionRow(
		discord.NewSecondaryButton("查看完整内容", buttonID(key, "view", 0)),
		discord.NewDangerButton("删除", buttonID(key, "deleteJob", 0)),
		discord.NewSecondaryButton("关闭", buttonID(key, "close", 0))))
	return reply{text: text, rows: rows}
}

func (a *App) askCancelBroadcast(ctx context.Context, who caller, p community.Principal, id int64) reply {
	j, err := a.jobs.bc.Get(ctx, p, id)
	if err != nil {
		return workflowError(err)
	}
	if j.Status != "active" && j.Status != "paused" {
		return plain(fmt.Sprintf("广播 #%d 已结束。", id))
	}
	d := draft{kind: "cancelJob", job: j}
	return a.ask(who, d, fmt.Sprintf("取消广播 #%d · %s · %s\n目标 %s\n%s\n\n确认后停止后续投递，已发消息和投递记录保留。如需稍后继续，请改用「暂停」。", id, broadcastState(j.Status), timing(j.Spec), view.Clip(idList(j.Targets), 400), view.Text(j.Body, 1000)))
}

// A scheduled tick increments the revision even on an unchanged plan. Never
// carry a confirmation across an edit to the content, interval or target set.
func (a *App) changePlan(ctx context.Context, p community.Principal, j broadcast.Job, op string, spec broadcast.Spec) error {
	if j.Status == "active" && j.Period > 0 {
		current, err := a.jobs.bc.Get(ctx, p, j.ID)
		if err != nil {
			return err
		}
		if current.Status == "active" && current.At.After(j.At) && current.Period == j.Period && current.Body == j.Body && slices.Equal(current.Targets, j.Targets) {
			j.Revision = current.Revision
		}
	}
	return a.jobs.bc.Change(ctx, p, j.ID, j.Revision, op, spec)
}

func (a *App) broadcastButton(ctx context.Context, who caller, p community.Principal, act action) reply {
	d := *act.panel.draft
	switch act.operation {
	case "draft":
		s := d.previews[act.page]
		return a.ask(who, draft{kind: "discardDraft", id: s.ID}, fmt.Sprintf("草稿 D%d · 仅自己可见\n%s\n目标 %s\n%s\n\n仅点击「确认删除草稿」才会移除这份草稿。", s.ID, s.When, view.Clip(s.Targets, 300), view.Text(s.Body, 1250)))
	case "jobs":
		return a.broadcastList(ctx, who, p, d.query, act.page)
	case "open":
		return a.broadcastDetail(ctx, who, p, d.jobList[act.page].ID)
	case "back":
		return a.broadcastDetail(ctx, who, p, d.job.ID)
	case "cancelJob":
		return a.askCancelBroadcast(ctx, who, p, d.job.ID)
	case "deleteJob":
		j := d.job
		return a.ask(who, draft{kind: "deleteJob", job: j}, fmt.Sprintf("删除广播 #%d · %s\n%s\n\n确认后停止计划并从面板移除任务，已发消息不会撤回。", j.ID, timing(j.Spec), view.Text(j.Body, 1000)))
	case "sendNow":
		if !a.jobs.writes.Broadcast {
			return plain(denied)
		}
		results, err := a.jobs.bc.NowOnce(ctx, p, d.job.ID, d.job.Revision)
		if err != nil {
			if len(results) > 0 {
				return plain(fmt.Sprintf("广播 #%d 手动发送中断，请先在「投递」核对各目标，勿重复发送。", d.job.ID))
			}
			return workflowError(err)
		}
		var blocks []view.Block
		for _, result := range results {
			blocks = append(blocks, view.Block{Body: fmt.Sprintf("频道 %d · %s", result.Target, outcomeText(result.Outcome))})
		}
		return a.privatePages(who, fmt.Sprintf("广播 #%d · 手动发送 · 不改变原计划", d.job.ID), blocks)
	case "recallJob":
		return a.askRecall(ctx, who, p, d.job.ID)
	case "pause", "resume":
		if !a.jobs.writes.Broadcast {
			return a.jobs.stop(fmt.Sprintf("已核对广播 #%d 的操作入口。", d.job.ID))
		}
		if err := a.changePlan(ctx, p, d.job, act.operation, broadcast.Spec{}); err != nil {
			return workflowError(err)
		}
		return a.broadcastDetail(ctx, who, p, d.job.ID)
	}
	return plain(expired)
}
func (a *App) confirmBroadcast(ctx context.Context, who caller, p community.Principal, d draft) reply {
	if d.kind == "deleteJob" {
		if err := a.changePlan(ctx, p, d.job, "delete", broadcast.Spec{}); err != nil {
			return workflowError(err)
		}
		return plain(fmt.Sprintf("已删除广播 #%d，已发消息保留。", d.job.ID))
	}
	if d.kind == "cancelJob" {
		if err := a.changePlan(ctx, p, d.job, "cancel", broadcast.Spec{}); err != nil {
			return workflowError(err)
		}
		return plain(fmt.Sprintf("已取消广播 #%d，后续投递已停止。可用 /定时广播 投递 查看历史记录。", d.job.ID))
	}
	if d.kind == "allow" {
		if who.tier != config.Owner {
			return plain(denied)
		}
		if err := a.jobs.bc.Allow(ctx, p, d.user, d.approval); err != nil {
			return workflowError(err)
		}
		return plain("已更新本服广播白名单。")
	}
	if d.kind == "recallJob" {
		return a.recallBroadcast(ctx, who, p, d)
	}
	return plain(expired)
}
