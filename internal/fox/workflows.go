package fox

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"

	"fox-dayi-bot/internal/broadcast"
	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/discordapi"
	"fox-dayi-bot/internal/jobs"
	"fox-dayi-bot/internal/moderation"
	"fox-dayi-bot/internal/ops"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/internal/view"
)

type workflows struct {
	source   community.MessageReader
	mod      *moderation.Engine
	bc       *broadcast.Engine
	writes   config.Workflows
	isolated bool
}

// Preview uses the same database for real read-only history and job lists.
// Mutating operations require an explicitly supplied, isolated platform.
func preview(db *sql.DB, c *config.Config, reader community.MessageReader) workflows {
	return workflows{source: reader, mod: &moderation.Engine{DB: db, Config: c}, bc: broadcast.New(db, c, nil)}
}

type workflowPlatform interface {
	community.Platform
	community.MessageReader
}

// StartWorkflows is called exactly once, before the gateway accepts events.
func (a *App) StartWorkflows(ctx context.Context) (*jobs.Runtime, error) {
	enabled := a.cfg.Workflows
	if !enabled.Broadcast && !enabled.Moderation {
		return nil, nil
	}
	writer := discordapi.Writer{Reader: discordapi.Reader{API: a.api}}
	return a.attach(ctx, writer, enabled, func(code string, id int64) {
		a.Failure(ops.WorkflowEvent(code), uint64(max(id, 0)))
	}, false)
}

func (a *App) attach(ctx context.Context, p workflowPlatform, enabled config.Workflows, alert func(string, int64), isolated bool) (*jobs.Runtime, error) {
	rt, err := jobs.OpenEnabled(ctx, a.store.DB(), a.cfg, p, a.now, alert, enabled)
	if err != nil {
		return nil, err
	}
	next := preview(a.store.DB(), a.cfg, p)
	if enabled.Moderation {
		next.mod = rt.Moderation
	}
	if enabled.Broadcast {
		next.bc = rt.Broadcast
	}
	next.writes = enabled
	next.isolated = isolated
	a.jobs = next
	return rt, nil
}

func (w workflows) enabled(kind string) bool {
	switch kind {
	case "broadcast", "allow", "recallJob", "cancelJob", "deleteJob":
		return w.writes.Broadcast
	case "punish", "cancel", "cancelAll", "revoke", "resolve":
		return w.writes.Moderation
	}
	return false
}
func (w workflows) label(kind string) string {
	if !w.enabled(kind) {
		return "私密预览"
	}
	if w.isolated {
		return "隔离演练"
	}
	return "实际执行"
}
func (w workflows) stop(s string) reply {
	return plain("**私密预览**\n" + view.Clip(s, 1650) + "\n\n当前仅展示流程，数据和服务器保持原样。")
}

func operationCommands() []discord.ApplicationCommandCreate {
	sub := func(name, desc string, options ...discord.ApplicationCommandOption) discord.ApplicationCommandOption {
		return discord.ApplicationCommandOptionSubCommand{Name: name, Description: desc, Options: options}
	}
	choice := func(name, desc string, items ...string) discord.ApplicationCommandOptionString {
		opt := discord.ApplicationCommandOptionString{Name: name, Description: desc, Required: true}
		for _, item := range items {
			opt.Choices = append(opt.Choices, discord.ApplicationCommandOptionChoiceString{Name: item, Value: item})
		}
		return opt
	}
	selector := discord.ApplicationCommandOptionUser{Name: "用户", Description: "选择目标成员"}
	uid := stringOption("用户id", "或输入 Discord 用户 ID", 20, false)
	target := stringOption("目标", "用户 ID", 20, true)
	number := stringOption("编号", "记录或操作编号", 19, true)
	cancelNumber := stringOption("编号", "选择要取消的广播，可输入编号或正文搜索", 100, true)
	cancelNumber.Autocomplete = true
	before := stringOption("早于", "从此编号往前查，留空显示最新记录", 19, false)
	basis := stringOption("依据", "填写核对过的审计依据", 1000, true)
	return []discord.ApplicationCommandCreate{
		discord.MessageCommandCreate{Name: "愉悦送走"},
		discord.MessageCommandCreate{Name: "远距送走"},
		discord.MessageCommandCreate{Name: "预约送走"},
		discord.SlashCommandCreate{Name: "快速处罚", Description: "按当前服消息链接处理，查询历史与预约", Options: []discord.ApplicationCommandOption{
			sub("消息", "通过同服消息链接发起处理", stringOption("链接", "Discord 原消息链接", 300, true), choice("方式", "选择操作方式", "普通", "远距")),
			sub("查询", "查询用户在全部服务器的历史记录", selector, uid),
			sub("详情", "按记录编号查看分服结果和处理明细", number),
			sub("撤销", "定位全局最近一次有效处罚", target),
			sub("例外撤销", "逐项核对永久无法恢复的身份组（Owner）", target, stringOption("移除项", "原始移除操作编号", 19, true), basis),
			sub("配置", "共同维护全服处罚原因、私信及公告"),
			sub("预约列表", "查看正在等待的预约"),
			sub("取消预约", "按编号选择一条预约", number),
			sub("取消我的预约", "查看并确认取消本人的待执行预约"),
		}},
		discord.SlashCommandCreate{Name: "处罚核实", Description: "查阅和核实结果未知的身份组操作（Owner）", Options: []discord.ApplicationCommandOption{
			sub("待核实", "查看待核实项目和已知结果"),
			sub("异常", "查看待办、异常投递、留证残留和投票结果", before),
			sub("确认", "根据审计证据提交结论", number, choice("结果", "身份组操作是否已经生效", "已生效", "未生效"), basis),
		}},
		discord.SlashCommandCreate{Name: "定时广播", Description: "管理本服定点单次、循环广播和投递记录", Options: []discord.ApplicationCommandOption{
			sub("面板", "查找本服广播任务或自己的私密草稿", stringOption("搜索", "搜索广播正文、创建者或自己的草稿正文", 120, false)),
			sub("创建", "创建定点单次或可选首发时间的循环广播，默认发至当前频道或子区", discord.ApplicationCommandOptionChannel{Name: "频道", Description: "预选目标频道，默认 ID 保持原样时只发至所选频道", ChannelTypes: broadcastChannelTypes}),
			sub("取消", "确认后结束指定的定时广播，保留投递记录", cancelNumber),
			sub("状态", "按编号查看投递结果", number),
			sub("投递", "按广播编号查看各轮投递的目标与结果", number, before),
			sub("白名单", "查看本服规则，Owner 可增删目标", choice("操作", "白名单操作", "查看", "添加", "移除"), stringOption("目标", "频道或子区 ID", 20, false)),
		}},
	}
}
func number(s string) (int64, bool) {
	n, err := strconv.ParseInt(s, 10, 64)
	return n, err == nil && n > 0 && strconv.FormatInt(n, 10) == s
}
func workflowError(err error) reply {
	if errors.Is(err, community.ErrDenied) {
		return plain(denied)
	}
	for _, known := range []error{community.ErrInvalid, community.ErrUnavailable, moderation.ErrLocked, moderation.ErrBasis, moderation.ErrConfirm, moderation.ErrEvidence, moderation.ErrNothing, moderation.ErrDuplicate, storage.ErrChanged} {
		if errors.Is(err, known) {
			return plain(known.Error() + "。")
		}
	}
	if errors.Is(err, sql.ErrNoRows) {
		return plain("找不到指定记录。")
	}
	return plain("处理结果需要核对，请检查记录或联系 Owner。")
}
func (a *App) privatePages(who caller, title string, blocks []view.Block) reply {
	if len(blocks) == 0 {
		return plain("**" + title + "**\n暂无记录。")
	}
	pages := view.Pages(blocks)
	if len(pages) == 1 {
		return plain("**" + title + "**\n\n" + pages[0])
	}
	p := panel{kind: historyPanel, title: title, pages: pages, ownerOnly: who.tier == config.Owner}
	id := a.panels.add(who, p, a.now())
	if id == "" {
		return plain(busy)
	}
	return pageReply(id, p, 0, who.tier)
}
func nameID(name string, id community.ID) string {
	if id == 0 {
		return "未记录"
	}
	if name == "" {
		return id.String()
	}
	return fmt.Sprintf("%s (%d)", view.Text(name, 48), id)
}
func idList(ids []community.ID) string {
	parts := make([]string, len(ids))
	for i, v := range ids {
		parts[i] = v.String()
	}
	if len(parts) == 0 {
		return "空"
	}
	return strings.Join(parts, "、")
}
