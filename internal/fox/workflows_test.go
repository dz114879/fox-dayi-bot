package fox

import (
	"strings"
	"sync"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/discordapi"
	"fox-dayi-bot/internal/sim"
	"github.com/disgoorg/disgo/discord"
)

func workflowsFixture(t *testing.T) (*harness, *sim.Discord) {
	h := setup(t)
	cfg := h.app.cfg
	g := cfg.Guilds[10]
	g.Logs = []community.ID{111}
	g.Remove = []community.ID{17}
	g.Vote = 112
	cfg.Guilds[10] = g
	d := sim.New()
	for _, channel := range []sim.ID{100, 101, 111, 112} {
		d.Channels[channel] = community.Channel{ID: channel, Guild: 10}
	}
	for _, user := range []sim.ID{1, 2, 99} {
		d.Permissions[sim.Pair{Guild: 100, User: user}] = community.Access{View: true, History: true}
	}
	for _, id := range []sim.ID{1, 2, 3, 44, 45, 46} {
		d.Members[sim.Pair{Guild: 10, User: id}] = community.Member{Present: true, Roles: []sim.ID{17}, Name: "演练"}
	}
	if err := sim.SeedNotices(t.Context(), h.app.store.DB()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.app.attach(t.Context(), d, config.Workflows{Broadcast: true, Moderation: true}, nil, true); err != nil {
		t.Fatal(err)
	}
	return h, d
}

func delegatedFixture(t *testing.T) (*harness, *sim.Discord) {
	t.Helper()
	h, d := workflowsFixture(t)
	guilds := h.app.cfg.Guilds
	source, host := guilds[10], guilds[20]
	source.Group, source.Management, source.Logs, source.Vote = "pair", 20, nil, 0
	host.Group, host.Logs, host.Vote = "pair", []community.ID{211}, 212
	guilds[10], guilds[20] = source, host
	for _, id := range []sim.ID{211, 212} {
		d.Channels[id] = community.Channel{ID: id, Guild: 20}
	}
	return h, d
}

func targetMessage(name, user string, bot bool) object {
	command := inspectMessage("88", object{"author": object{"id": user, "username": "模拟成员", "bot": bot}})
	command["name"] = name
	return command
}
func subCommand(name, sub string, opts ...object) object {
	return slash(name, object{"name": sub, "type": 1, "options": opts})
}
func (h *harness) openBroadcast(who actorInfo) wire {
	h.t.Helper()
	r := h.call(who, subCommand("定时广播", "创建"))
	if h.ack != discord.InteractionResponseTypeModal {
		h.t.Fatal("creation did not open the modal immediately")
	}
	return r
}
func form(id string, fields ...object) object {
	for _, field := range fields {
		if field["custom_id"] == "reason" {
			fields = append(fields, pick("weight", "1"), pick("essay", "auto"))
			break
		}
	}
	return rawForm(id, fields...)
}
func pick(id string, values ...string) object {
	return object{"type": 3, "custom_id": id, "values": values}
}
func rawForm(id string, fields ...object) object {
	var components []object
	for _, f := range fields {
		components = append(components, object{"type": discord.ComponentTypeLabel, "component": f})
	}
	return object{"custom_id": id, "components": components}
}
func input(k, v string) object { return object{"type": 4, "custom_id": k, "value": v} }
func channelInput(ids ...string) object {
	return object{"type": 8, "custom_id": "channels", "values": ids}
}
func choice(v string) object { return object{"type": 3, "custom_id": "reason", "values": []string{v}} }
func TestPreviewModalAndAccess(t *testing.T) {
	h, d := workflowsFixture(t)
	h.app.jobs = preview(h.app.store.DB(), h.app.cfg, d)
	expect(t, h.call(member, targetMessage("愉悦送走", "44", false)), denied)
	expect(t, h.call(trusted, targetMessage("远距送走", "44", true)), "社区成员")
	expect(t, h.call(trusted, targetMessage("远距送走", "99", false)), "社区成员")
	expect(t, h.call(trusted, targetMessage("愉悦送走", "44", false)), "私密预览")
	if strings.Contains(h.formJSON, "disabled") || !strings.Contains(h.formJSON, "违规第三方") || !strings.Contains(h.formJSON, `"default":true`) {
		t.Fatal(h.formJSON)
	}
	data := form(h.form.CustomID, choice("third"))
	expect(t, h.call(owner, data), "只有发起人")
	r := h.call(trusted, data)
	expect(t, r, "模拟成员")
	expect(t, h.call(trusted, data), expired)
	expect(t, h.call(trusted, click(r.button("确认预览"))), "数据和服务器保持原样")
	expect(t, h.call(trusted, subCommand("快速处罚", "查询", str("用户id", "44"))), "暂无")
	expect(t, h.call(trusted, subCommand("快速处罚", "消息", str("链接", "https://discord.com/channels/20/100/88"), str("方式", "远距"))), "当前服务器")
	expect(t, h.call(role, targetMessage("远距送走", "44", false)), "远距送走")
	expect(t, h.call(member, form(h.form.CustomID, choice("custom"), input("custom", "自定义示例"))), denied)
	expect(t, h.openBroadcast(owner), "新增广播")
	expect(t, h.call(owner, form(h.form.CustomID, channelInput("100", "100"), input("body", "公告"), input("when", "10"))), "互不重复")
}

func TestContextPunishmentRechecksSourceAccess(t *testing.T) {
	for _, tc := range []struct {
		name, mode string
		confirm    bool
		user       community.ID
		access     community.Access
	}{
		{"normal lost history", "愉悦送走", false, 2, community.Access{View: true}},
		{"remote bot lost visibility", "远距送走", false, 99, community.Access{History: true}},
		{"appointment lost history", "预约送走", false, 2, community.Access{View: true}},
		{"confirm lost history", "愉悦送走", true, 2, community.Access{View: true}},
		{"confirm bot lost history", "愉悦送走", true, 99, community.Access{View: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, d := workflowsFixture(t)
			h.call(trusted, targetMessage(tc.mode, "44", false))
			fields := []object{choice("third")}
			if tc.mode == "预约送走" {
				fields = append(fields, input("delay", "1m"))
			}
			submit := form(h.form.CustomID, fields...)
			if tc.confirm {
				preview := h.call(trusted, submit)
				submit = click(preview.button("确认执行"))
			}
			d.Permissions[sim.Pair{Guild: 100, User: tc.user}] = tc.access
			r := h.call(trusted, submit)
			if len(d.Changes) != 0 || len(d.Sent) != 0 || r.button("确认执行") != "" {
				t.Fatalf("accepted after permission loss: role writes=%d sends=%d reply=%s", len(d.Changes), len(d.Sent), r.Content)
			}
			expect(t, r, "读取")
			expect(t, h.call(trusted, subCommand("快速处罚", "查询", str("用户id", "44"))), "暂无")
		})
	}
}

func TestContextPunishmentChannelRestrictions(t *testing.T) {
	for _, kind := range []string{"private", "voice", "unavailable", "cross-guild"} {
		t.Run(kind, func(t *testing.T) {
			h, d := workflowsFixture(t)
			h.call(owner, targetMessage("远距送走", "44", false))
			ch := d.Channels[100]
			switch kind {
			case "private":
				ch.PrivateThread = true
				d.Permissions[sim.Pair{Guild: 100, User: 1}] = community.Access{View: true, History: true, ManageThreads: true}
			case "voice":
				ch.Voice = true
				d.Permissions[sim.Pair{Guild: 100, User: 99}] = community.Access{View: true, History: true, Connect: true}
			case "unavailable":
				d.ReadError = community.ErrUnavailable
			case "cross-guild":
				ch.Guild = 20
			}
			d.Channels[100] = ch
			expect(t, h.call(owner, form(h.form.CustomID, choice("third"))), "都能读取")
			expect(t, h.call(owner, subCommand("快速处罚", "查询", str("用户id", "44"))), "暂无")
			if len(d.Changes)+len(d.Sent) != 0 {
				t.Fatal("unverified Owner request caused writes")
			}
		})
	}
}

func TestContextAppointmentUsesSavedEvidenceWhenDue(t *testing.T) {
	h, d := workflowsFixture(t)
	d.Channels[100] = community.Channel{Guild: 10, ID: 100, PrivateThread: true}
	d.Permissions[sim.Pair{Guild: 100, User: 2}] = community.Access{View: true, History: true, ThreadMember: true}
	d.Permissions[sim.Pair{Guild: 100, User: 99}] = community.Access{View: true, History: true, ManageThreads: true}
	h.call(trusted, targetMessage("预约送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"), input("delay", "1m"))), "等待执行")
	clear(d.Permissions)
	h.at = h.at.Add(time.Minute)
	work, err := h.app.jobs.mod.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal("appointment not claimed", err)
	}
	if err := work(t.Context()); err != nil || len(d.Changes) != 1 {
		t.Fatal(err, d.Changes)
	}
	snapshots := 0
	for _, msg := range d.Sent {
		if msg.Kind == "snapshot" {
			snapshots++
		}
	}
	if snapshots != 1 {
		t.Fatal("unexpected snapshot count", snapshots)
	}
}

func TestConcurrentConfirmationExecutesOnce(t *testing.T) {
	h, d := workflowsFixture(t)
	h.call(trusted, targetMessage("愉悦送走", "44", false))
	r := h.call(trusted, form(h.form.CustomID, choice("third")))
	who := caller{identity: identity{guild: 10, channel: 100, user: 2}, tier: config.Trusted}
	p := community.Principal{Guild: 10, User: 2}
	// Both interactions have been authorized before either consumes the panel.
	act, problem := h.app.panels.resolve(who, r.button("确认执行"), h.at)
	if problem != "" {
		t.Fatal(problem)
	}
	var replies [2]reply
	var wg sync.WaitGroup
	for i := range replies {
		wg.Go(func() { replies[i] = h.app.workflowButton(t.Context(), who, p, act) })
	}
	wg.Wait()
	if len(d.Changes) != 1 || (replies[0].text == expired) == (replies[1].text == expired) {
		t.Fatal(replies, d.Changes)
	}
}

func TestInteractionFromFormToHistoryAndRevoke(t *testing.T) {
	h, d := workflowsFixture(t)
	start := targetMessage("愉悦送走", "44", false)
	h.call(trusted, start)
	r := h.call(trusted, form(h.form.CustomID, choice("third")))
	expect(t, h.call(trusted, click(r.button("取消"))), "已关闭")
	if len(d.Changes) != 0 {
		t.Fatal("canceled operation ran")
	}
	h.call(trusted, start)
	r = h.call(trusted, form(h.form.CustomID, choice("cloud")))
	confirm := click(r.button("确认执行"))
	expect(t, h.call(trusted, confirm), "有效 1 次")
	expect(t, h.call(trusted, confirm), expired)
	if len(d.Changes) != 1 {
		t.Fatal(d.Changes)
	}
	hist := subCommand("快速处罚", "查询", str("用户id", "44"))
	expect(t, h.call(role, hist), "付费云酒馆")
	r = h.call(trusted, subCommand("快速处罚", "撤销", str("目标", "44")))
	expect(t, h.call(trusted, click(r.button("确认执行"))), "已撤销")
	expect(t, h.call(trusted, hist), "有效处罚 0 次")
	h.call(trusted, targetMessage("预约送走", "45", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("flush"), input("delay", "1m"))), "等待执行")
	expect(t, h.call(trusted, subCommand("快速处罚", "预约列表")), "劝冲水")
	r = h.call(trusted, subCommand("快速处罚", "取消我的预约"))
	expect(t, h.call(trusted, click(r.button("确认执行"))), "已取消")
	h.at = h.at.Add(2 * time.Minute)
	job, err := h.app.jobs.mod.Claim(t.Context(), h.at)
	if job != nil || err != nil || len(d.Changes) != 2 {
		t.Fatal(err, d.Changes)
	}
}
func TestRemoteLinkAndOwnerReview(t *testing.T) {
	h, d := workflowsFixture(t)
	command := subCommand("快速处罚", "消息", str("链接", "https://discord.com/channels/10/101/98"), str("方式", "远距"))
	d.Permissions[sim.Pair{Guild: 101, User: 99}] = community.Access{View: true, History: true}
	d.Messages[sim.Pair{Guild: 101, User: 98}] = community.Message{Guild: 10, Channel: 101, ID: 98, Author: 44}
	blocked := h.call(trusted, command)
	expect(t, blocked, "都能读取")
	if blocked.button("填写处罚表单") != "" || h.form.CustomID != "" || len(d.Changes) != 0 {
		t.Fatal("cross-channel read bypass")
	}
	d.Permissions[sim.Pair{Guild: 101, User: 2}] = community.Access{View: true, History: true}
	d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
	open := click(h.call(trusted, command).button("填写处罚表单"))
	expect(t, h.call(owner, open), "只有发起人")
	expect(t, h.call(trusted, open), "远距送走")
	expect(t, h.call(trusted, form(h.form.CustomID, choice("custom"), input("custom", "演练"))), "结果待核实")
	expect(t, h.call(trusted, open), expired)
	pending := subCommand("处罚核实", "待核实")
	expect(t, h.call(trusted, pending), denied)
	expect(t, h.call(owner, pending), "操作 #1")
	r := h.call(owner, subCommand("处罚核实", "确认", str("编号", "1"), str("结果", "已生效"), str("依据", "已查审计")))
	expect(t, h.call(owner, click(r.button("确认执行"))), "有效 1 次")
	if len(d.Changes) != 1 {
		t.Fatal(d.Changes)
	}
}
func TestLinkRechecksAuthorAndAccessAfterPreflight(t *testing.T) {
	h, d := workflowsFixture(t)
	key := sim.Pair{Guild: 100, User: 98}
	msg := community.Message{Guild: 10, Channel: 100, ID: 98, Author: 44}
	d.Messages[key] = msg
	cmd := subCommand("快速处罚", "消息", str("链接", msg.Link()), str("方式", "普通"))
	open := func() object {
		prompt := h.call(trusted, cmd)
		expect(t, prompt, "<@44>")
		h.call(trusted, click(prompt.button("填写处罚表单")))
		return form(h.form.CustomID, choice("third"))
	}
	submit := open()
	changed := msg
	changed.Author = 45
	d.Messages[key] = changed
	expect(t, h.call(trusted, submit), "都能读取")
	d.Messages[key] = msg
	confirm := h.call(trusted, open())
	delete(d.Permissions, sim.Pair{Guild: 100, User: 2})
	expect(t, h.call(trusted, click(confirm.button("确认执行"))), "读取权限或作者已变化")
	if len(d.Changes)+len(d.Sent) != 0 {
		t.Fatal("link preflight bypassed a subsequent access or author check")
	}
}

func TestBroadcastInteractions(t *testing.T) {
	h, d := workflowsFixture(t)
	white := subCommand("定时广播", "白名单", str("操作", "添加"), str("目标", "101"))
	expect(t, h.call(trusted, white), denied)
	r := h.call(owner, white)
	expect(t, h.call(owner, click(r.button("确认执行"))), "已更新")
	command := subCommand("定时广播", "面板", str("搜索", "循环"))
	r = h.call(trusted, command)
	r = h.call(trusted, click(r.button("新增")))
	expect(t, r, "新增广播")
	create := func(n string) object {
		return form(h.form.CustomID, channelInput("101"), input("when", n), input("body", "循环公告"))
	}
	expect(t, h.call(trusted, create("1")), "最少 10 分钟")
	h.openBroadcast(trusted)
	r = h.call(trusted, create("10"))
	expect(t, r, "投递成功 1")
	expect(t, h.call(trusted, click(r.button("编辑"))), "编辑广播")
	r = h.call(trusted, form(h.form.CustomID, input("targets", "101"), input("body", "循环变更"), input("when", "20")))
	expect(t, r, "循环变更")
	r = h.call(trusted, click(r.button("暂停")))
	expect(t, r, "已暂停")
	r = h.call(trusted, click(r.button("恢复")))
	expect(t, r, "运行中")
	if len(d.Sent) != 1 {
		t.Fatal("unexpected sends", len(d.Sent))
	}
	r = h.call(trusted, command)
	r = h.call(trusted, click(r.button("详情 #1")))
	r = h.call(trusted, click(r.button("取消广播")))
	expect(t, h.call(trusted, click(r.button("确认取消广播"))), "已取消广播")
	expect(t, h.call(trusted, command), "已结束")
}

func TestPersistentVoteButtons(t *testing.T) {
	h, d := workflowsFixture(t)
	h.call(trusted, targetMessage("远距送走", "44", false))
	h.call(trusted, form(h.form.CustomID, choice("third")))
	status, err := h.app.jobs.mod.VoteStatus(t.Context(), community.Principal{Guild: 10, User: 2}, 1)
	if err != nil {
		t.Fatal(err)
	}
	h.votePanel = status.Panel.String()
	first, second, outsider := trusted, role, member
	first.channel = "112"
	second.channel = "112"
	outsider.channel = "112"
	yes := click(discordapi.VoteID(1, true))
	expect(t, h.call(outsider, yes), denied)
	expect(t, h.call(trusted, yes), denied)
	expect(t, h.call(first, yes), "同意 1 票")
	h.at = h.at.Add(1000 * time.Hour)
	expect(t, h.call(first, yes), "已处理")
	expect(t, h.call(second, yes), "已删除原消息")
	expect(t, h.call(first, yes), "操作状态已变化")
	var removed, edits int
	for _, d := range d.Sent {
		switch d.Kind {
		case "delete_original":
			removed++
			if d.Message != 88 || d.Channel != 100 {
				t.Fatal(d)
			}
		case "edit_vote":
			edits++
		}
	}
	if removed != 1 || edits != 1 {
		t.Fatal(removed, edits)
	}
}

func TestDelegatedPunishmentAndVote(t *testing.T) {
	h, d := delegatedFixture(t)
	h.call(trusted, targetMessage("远距送走", "44", false))
	r := h.call(trusted, form(h.form.CustomID, choice("third")))
	expect(t, r, "有效 1 次")
	expect(t, r, "https://discord.com/channels/10/100/88")
	if strings.Contains(r.Content, "未找到管理日志目标") {
		t.Fatal(r.Content)
	}
	detail := subCommand("快速处罚", "详情", str("编号", "1"))
	r = h.call(trusted, detail)
	expect(t, r, "/channels/20/")
	expect(t, r, "投票")
	v, err := h.app.jobs.mod.VoteStatus(t.Context(), community.Principal{Guild: 20, User: 4}, 1)
	if err != nil {
		t.Fatal(err)
	}
	r = h.call(owner, detail)
	expect(t, r, "https://discord.com/channels/20/212/"+v.Panel.String())
	if strings.Count(r.Content, "/channels/20/211/") != 2 || strings.Count(r.Content, "/channels/10/100/") != 2 || strings.Contains(r.Content, "/channels/10/212/") {
		t.Fatal("incorrect snapshot, card, original, public or vote links", r.Content)
	}

	h.votePanel = v.Panel.String()
	yes := click(discordapi.VoteID(1, true))
	expect(t, h.call(actorInfo{"2", "20", "212", nil}, yes), denied)
	expect(t, h.call(actorInfo{"2", "10", "212", nil}, yes), denied)
	expect(t, h.call(actorInfo{"4", "20", "212", nil}, yes), "同意 1 票")
	expect(t, h.call(actorInfo{"1", "20", "212", nil}, yes), "已删除原消息")
	removed := 0
	for _, msg := range d.Sent {
		if msg.Kind == "delete_original" {
			removed++
			if msg.Guild != 10 || msg.Channel != 100 || msg.Message != 88 {
				t.Fatal(msg)
			}
		}
	}
	if removed != 1 {
		t.Fatalf("expected one original message deletion, got %d", removed)
	}
}

func TestRevokeAfterManagementChanges(t *testing.T) {
	h, _ := delegatedFixture(t)
	h.call(trusted, targetMessage("远距送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"))), "有效 1 次")
	g := h.app.cfg.Guilds[10]
	g.Management, g.Logs = 0, []community.ID{111}
	h.app.cfg.Guilds[10] = g
	r := h.call(trusted, subCommand("快速处罚", "撤销", str("目标", "44")))
	expect(t, h.call(trusted, click(r.button("确认执行"))), "未找到管理日志目标，无法发送撤销日志")
	expect(t, h.call(owner, subCommand("快速处罚", "详情", str("编号", "1"))), "/channels/20/211/")
}

func TestCancelNewBookingProtected(t *testing.T) {
	h, _ := workflowsFixture(t)
	book := func(user string) {
		h.call(trusted, targetMessage("预约送走", user, false))
		expect(t, h.call(trusted, form(h.form.CustomID, choice("third"), input("delay", "1h"))), "等待执行")
	}
	book("44")
	r := h.call(trusted, subCommand("快速处罚", "取消我的预约"))
	book("45")
	expect(t, h.call(trusted, click(r.button("确认执行"))), "操作状态已变化")
	list := h.call(trusted, subCommand("快速处罚", "预约列表"))
	expect(t, list, "记录 #1")
	expect(t, list, "记录 #2")
}

// Exercise the configured writer using the SDK and an in-memory HTTP transport.
// Either workflow must be independently deployable while the other is read-only.
func TestIndependentWorkflowSwitches(t *testing.T) {
	for _, m := range []config.Workflows{{}, {Broadcast: true}, {Moderation: true}, {Broadcast: true, Moderation: true}} {
		h := setup(t)
		if err := sim.SeedNotices(t.Context(), h.app.store.DB()); err != nil {
			t.Fatal(err)
		}
		h.app.cfg.Workflows = m
		g := h.app.cfg.Guilds[10]
		g.Remove = []community.ID{17}
		g.Logs = []community.ID{111}
		g.Vote = 112
		h.app.cfg.Guilds[10] = g
		rt, err := h.app.StartWorkflows(t.Context())
		if err != nil || (rt != nil) != (m.Moderation || m.Broadcast) {
			t.Fatal(m, err)
		}
		if rt != nil && ((rt.Broadcast != nil) != m.Broadcast || (rt.Moderation != nil) != m.Moderation) {
			t.Fatal("incorrect scheduler", m)
		}
		var removed, posted int
		h.onRequest = func(r request) (int, string) {
			switch r.method + " " + r.path {
			case "GET /channels/100":
				return 200, `{"id":"100","type":0,"guild_id":"10"}`
			case "GET /guilds/10":
				return 200, `{"id":"10","owner_id":"1","roles":[{"id":"10","permissions":"66560"}]}`
			case "GET /guilds/10/members/2":
				return 200, `{"user":{"id":"2"},"roles":[]}`
			case "GET /guilds/10/members/99":
				return 200, `{"user":{"id":"99","bot":true},"roles":[]}`
			case "GET /guilds/10/members/44":
				return 200, `{"user":{"id":"44"},"roles":["17"]}`
			case "GET /guilds/10/members/1":
				return 200, `{"user":{"id":"1"},"roles":[]}`
			case "DELETE /guilds/10/members/44/roles/17":
				removed++
				return 204, ""
			case "GET /channels/111":
				return 200, `{"id":"111","type":0,"guild_id":"10"}`
			case "GET /channels/112":
				return 200, `{"id":"112","type":0,"guild_id":"10"}`
			case "GET /channels/101":
				return 200, `{"id":"101","type":0,"guild_id":"10"}`
			case "POST /users/@me/channels":
				return 200, `{"id":"222","type":1}`
			case "POST /channels/222/messages":
				return 200, `{"id":"531","channel_id":"222"}`
			case "POST /channels/111/messages":
				if strings.Contains(r.body, "message_reference") {
					return 200, `{"id":"530","channel_id":"111","message_reference":{"type":1,"message_id":"88","channel_id":"100"},"message_snapshots":[{"message":{"content":"test"}}]}`
				}
				return 200, `{"id":"529","channel_id":"111"}`
			case "POST /channels/112/messages":
				return 200, `{"id":"532","channel_id":"112"}`
			case "POST /channels/100/messages":
				return 200, `{"id":"528","channel_id":"100"}`
			case "POST /channels/101/messages":
				posted++
				return 200, `{"id":"527","channel_id":"101"}`
			}
			t.Fatalf("unexpected request %s %s", r.method, r.path)
			return 500, ""
		}
		label := func(enabled bool) string {
			if enabled {
				return "实际执行"
			}
			return "私密预览"
		}
		expect(t, h.call(trusted, targetMessage("远距送走", "44", false)), label(m.Moderation))
		r := h.call(trusted, form(h.form.CustomID, choice("third")))
		if m.Moderation {
			expect(t, r, "有效 1 次")
		} else {
			expect(t, r, "私密预览")
		}
		expect(t, h.openBroadcast(owner), label(m.Broadcast))
		r = h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "提醒"), input("when", "5")))
		if m.Broadcast {
			expect(t, r, "投递成功 1")
		} else {
			expect(t, r, "私密预览")
		}
		if (removed == 1) != m.Moderation || (posted == 1) != m.Broadcast || removed > 1 || posted > 1 {
			t.Fatal("mode isolation", m, removed, posted)
		}
	}
}

func TestTrustedEvidenceAndOwnerIssues(t *testing.T) {
	h, d := workflowsFixture(t)
	d.OnSend = func(m community.Delivery) community.Receipt {
		if m.Kind == "dm" {
			return community.Receipt{Outcome: community.Unknown}
		}
		return community.Receipt{ID: 833, Snapshot: m.Kind == "snapshot", Outcome: community.Done}
	}
	h.call(trusted, targetMessage("远距送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"))), "结果待核对")
	issues := subCommand("处罚核实", "异常")
	expect(t, h.call(trusted, issues), denied)
	expect(t, h.call(owner, issues), "待核对 1")
	detail := subCommand("快速处罚", "详情", str("编号", "1"))
	r := h.call(trusted, detail)
	expect(t, r, "操作 #1")
	expect(t, r, "/111/833")
	expect(t, r, "成员私信")
	r = h.call(owner, detail)
	expect(t, r, "/111/833")
	expect(t, r, "成员私信")
	expect(t, r, "等待下一票")
	expect(t, h.call(owner, subCommand("处罚核实", "异常", str("早于", "1"))), "暂无记录")
	expect(t, h.call(member, detail), denied)
}

func TestCleanupAndRecordsVisibility(t *testing.T) {
	h, d := delegatedFixture(t)
	d.OnSend = func(m community.Delivery) community.Receipt {
		if m.Kind == "clear_card" {
			return community.Receipt{Outcome: community.Failed}
		}
		return community.Receipt{ID: 822, Snapshot: m.Kind == "snapshot", Outcome: community.Done}
	}
	h.call(trusted, targetMessage("预约送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"), input("delay", "5m"))), "等待执行")
	r := h.call(owner, subCommand("快速处罚", "取消预约", str("编号", "1")))
	expect(t, h.call(owner, click(r.button("确认执行"))), "/channels/20/211/822")
	expect(t, h.call(owner, subCommand("处罚核实", "异常")), "留证残留")
	h.openBroadcast(owner)
	expect(t, h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "查询演练"), input("when", "1"))), "投递成功 1")
	history := subCommand("定时广播", "投递", str("编号", "1"))
	expect(t, h.call(owner, history), "/101/822")
	expect(t, h.call(trusted, history), denied)
	expect(t, h.call(owner, subCommand("定时广播", "投递", str("编号", "1"), str("早于", "1"))), "暂无记录")
}

func TestPrivateDetailsCheckOwnerOnPageTurn(t *testing.T) {
	h, d := workflowsFixture(t)
	d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
	h.call(trusted, targetMessage("远距送走", "44", false))
	h.call(trusted, form(h.form.CustomID, choice("custom"), input("custom", strings.Repeat("例", 352))))
	r := h.call(owner, subCommand("处罚核实", "确认", str("编号", "1"), str("结果", "已生效"), str("依据", strings.Repeat("依据", 499))))
	expect(t, h.call(owner, click(r.button("确认执行"))), "有效 1 次")
	first := h.call(owner, subCommand("快速处罚", "详情", str("编号", "1")))
	next := first.button("下一页")
	if next == "" {
		t.Fatal("expected audit on second page")
	}
	first2 := h.call(owner, subCommand("快速处罚", "详情", str("编号", "1")))
	expect(t, h.call(owner, click(first2.button("下一页"))), "操作审计")
	g := h.app.cfg.Guilds[10]
	g.Users = append(g.Users, 1)
	h.app.cfg.Guilds[10] = g
	h.app.cfg.Owner = 2
	expect(t, h.call(owner, click(next)), denied)
}

func TestBookingBlocksOpenConfirmationAndOtherEntrances(t *testing.T) {
	h, d := workflowsFixture(t)
	ctx := t.Context()
	d.Permissions[sim.Pair{Guild: 100, User: 3}] = community.Access{View: true, History: true}
	h.call(owner, targetMessage("愉悦送走", "44", false))
	old := h.call(owner, form(h.form.CustomID, choice("third")))
	h.call(trusted, targetMessage("预约送走", "44", false))
	book := h.call(trusted, form(h.form.CustomID, choice("cloud"), input("delay", "1m")))
	if book.button("取消预约") == "" {
		t.Fatal(book)
	}
	sent := len(d.Sent)
	expect(t, h.call(owner, click(old.button("确认执行"))), "预约编号：**#1**")
	for _, who := range []actorInfo{owner, trusted, role} {
		for _, mode := range []string{"愉悦送走", "预约送走", "远距送走"} {
			r := h.call(who, targetMessage(mode, "44", false))
			expect(t, r, "由 <@2> 预约")
			if (r.button("取消预约") != "") != (who.user != "3") || strings.Contains(r.Content, "付费云酒馆") {
				t.Fatal(r)
			}
		}
	}
	d.Messages[sim.Pair{Guild: 100, User: 98}] = community.Message{Guild: 10, Channel: 100, ID: 98, Author: 44}
	for _, mode := range []string{"普通", "远距"} {
		r := h.call(owner, subCommand("快速处罚", "消息", str("链接", "https://discord.com/channels/10/100/98"), str("方式", mode)))
		expect(t, r, "已被预约")
		if h.form.CustomID != "" || r.button("填写处罚表单") != "" || r.button("取消预约") == "" {
			t.Fatal("expected a conflict before opening the link modal")
		}
	}
	var n int
	if err := h.app.store.DB().QueryRowContext(ctx, "SELECT count(*) FROM cases").Scan(&n); err != nil || n != 1 || sent != len(d.Sent) || len(d.Changes) != 0 {
		t.Fatal(n, err, d.Sent)
	}
	verify := h.call(trusted, click(book.button("取消预约")))
	expect(t, h.call(trusted, click(verify.button("确认执行"))), "已取消")
	expect(t, h.call(owner, targetMessage("远距送走", "44", false)), "远距送走")
}
func TestInvalidWeight(t *testing.T) {
	h, d := workflowsFixture(t)
	for _, v := range [][]string{nil, {"0"}, {"3"}, {"1", "2"}} {
		h.call(trusted, targetMessage("远距送走", "44", false))
		expect(t, h.call(trusted, rawForm(h.form.CustomID, choice("third"), pick("weight", v...))), "计作")
	}
	if len(d.Changes)+len(d.Sent) != 0 {
		t.Fatal(d.Sent)
	}
}

func TestBookingListAndWeightedProfile(t *testing.T) {
	h, d := workflowsFixture(t)
	list := subCommand("快速处罚", "预约列表")
	for i := 0; i < 5; i++ {
		h.call(trusted, targetMessage("预约送走", "44", false))
		h.call(trusted, rawForm(h.form.CustomID, choice("plug"), pick("essay", "auto"), pick("weight", "2"), input("delay", "1m")))
		if i == 0 {
			r := h.call(role, list)
			expect(t, r, "假插头")
			detail := h.call(role, click(r.button("详情 #1")))
			if detail.button("取消预约") != "" {
				t.Fatal(detail)
			}
			expect(t, h.call(role, click(h.call(role, list).button("我的预约"))), "暂无")
			expect(t, h.call(actorInfo{"1", "20", "200", nil}, list), "暂无")
		}
		if i < 4 {
			r := h.call(trusted, list)
			detail := h.call(trusted, click(r.Components[1].Buttons[0].ID))
			verify := h.call(trusted, click(detail.button("取消预约")))
			expect(t, h.call(trusted, click(verify.button("确认执行"))), "已取消")
		}
	}
	h.at = h.at.Add(time.Minute)
	work, err := h.app.jobs.mod.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if err := work(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := h.call(trusted, subCommand("快速处罚", "查询", str("用户id", "44")))
	expect(t, r, "有效处罚 2 次 · 处罚记录 1 条 · 已撤销 0 条")
	expect(t, r, "#5 · 假插头 · 计 2 次")
	other := h.call(trusted, click(r.button("预约记录")))
	expect(t, other, "共 5 条记录")
	expect(t, h.call(trusted, click(other.button("下一页"))), "#1")
	if len(d.Changes) != 1 {
		t.Fatal(d.Changes)
	}
}
func TestCrossGuildBookingDoesNotDiscloseSource(t *testing.T) {
	h, d := workflowsFixture(t)
	h.call(trusted, targetMessage("预约送走", "44", false))
	h.call(trusted, form(h.form.CustomID, choice("custom"), input("custom", "仅原服可见"), input("delay", "1m")))
	saved := len(d.Sent)
	d.Channels[200] = community.Channel{ID: 200, Guild: 20}
	other := actorInfo{"4", "20", "200", nil}
	msg := targetMessage("远距送走", "44", false)
	msg["resolved"].(object)["messages"].(object)["88"].(object)["channel_id"] = "200"
	expect(t, h.call(other, msg), "读取权限")
	for _, id := range []community.ID{4, 99} {
		d.Permissions[sim.Pair{Guild: 200, User: id}] = community.Access{View: true, History: true}
	}
	for _, mode := range []string{"愉悦送走", "预约送走", "远距送走"} {
		msg["name"] = mode
		r := h.call(other, msg)
		expect(t, r, "预约编号：**#1**")
		if r.button("取消预约") != "" || strings.Contains(r.Content, "仅原服可见") || strings.Contains(r.Content, "https://") {
			t.Fatal(r)
		}
	}
	if len(d.Sent) != saved || len(d.Changes) != 0 {
		t.Fatal(d.Sent, d.Changes)
	}
}
func TestBookingListCancelOnlySelected(t *testing.T) {
	h, d := workflowsFixture(t)
	d.Permissions[sim.Pair{Guild: 100, User: 3}] = community.Access{View: true, History: true}
	for i, u := range []string{"44", "45", "46"} {
		by := trusted
		if i == 2 {
			by = role
		}
		h.call(by, targetMessage("预约送走", u, false))
		expect(t, h.call(by, form(h.form.CustomID, choice("plug"), input("delay", "1m"))), "等待执行")
	}
	list := subCommand("快速处罚", "预约列表")
	r := h.call(trusted, list)
	clickOne := click(r.button("详情 #2"))
	expect(t, h.call(actorInfo{"2", "10", "101", nil}, clickOne), "只有发起人")
	item := h.call(trusted, clickOne)
	review := h.call(trusted, click(item.button("取消预约")))
	expect(t, h.call(trusted, click(review.button("确认执行"))), "预约 #2 · 已取消")
	r = h.call(trusted, list)
	if r.button("详情 #1") == "" || r.button("详情 #2") != "" || r.button("详情 #3") == "" {
		t.Fatal(r)
	}
	other := h.call(trusted, click(r.button("详情 #3")))
	if other.button("取消预约") != "" {
		t.Fatal(other)
	}
	var snapshots, cards, announcements int
	for _, m := range d.Sent {
		switch m.Kind {
		case "appointment":
			announcements++
		case "clear_card", "clear_snapshot":
			if m.CaseID != 2 || m.Channel != 111 {
				t.Fatal(m)
			}
			if m.Kind == "clear_card" {
				cards++
			} else {
				snapshots++
			}
		}
	}
	if snapshots != 1 || cards != 1 || announcements != 3 {
		t.Fatal(d.Sent)
	}
}
