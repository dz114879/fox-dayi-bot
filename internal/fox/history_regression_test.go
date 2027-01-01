package fox

import (
	"strings"
	"testing"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/sim"
)

func TestLegacyHistoryLinkIsDisplayOnly(t *testing.T) {
	h, d := workflowsFixture(t)
	_, err := h.app.jobs.mod.DB.ExecContext(t.Context(), `INSERT INTO cases
		(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,effective,created_ms,updated_ms,source,legacy) VALUES
		('44','2','0','100','1045','legacy','','custom','[]','active',1,4,4,'legacy.local','{"original_message_link":"https://canary.discord.com/channels/10/100/1045?secret=abc"}'),
		('44','2','0','100','1046','legacy','','custom','[]','failed',0,3,3,'legacy.local','{"original_message_link":"https://evil.example/channels/10/100/1046"}'),
		('44','2','0','100','1047','legacy','','custom','[]','failed',0,2,2,'legacy.local','{"original_message_link":"https://discord.com/channels/10/100/999"}'),
		('44','2','0','0','3000','legacy','','custom','[]','revoked',0,1,1,'legacy.sync','{}')`)
	if err != nil {
		t.Fatal(err)
	}
	first := h.call(trusted, subCommand("快速处罚", "查询", str("用户id", "44")))
	detail := h.call(owner, subCommand("快速处罚", "详情", str("编号", "1")))
	for _, r := range []wire{first, detail} {
		expect(t, r, "https://discord.com/channels/10/100/1045")
		if strings.Contains(r.Content, "<https:") {
			t.Fatal("masked message link")
		}
		if strings.Count(r.Content, "https://") != 1 || strings.Contains(r.Content, "secret") {
			t.Fatal(r.Content)
		}
	}
	all := h.call(trusted, click(first.button("全部记录")))
	last := h.call(trusted, click(all.button("下一页")))
	for _, r := range []wire{all, last} {
		expect(t, r, "共 4 条记录")
		expect(t, r, "有效处罚 1 次")
	}
	expect(t, last, "历史同步")
	if strings.Contains(last.Content, "https://") {
		t.Fatal(last.Content)
	}
	expect(t, h.call(trusted, subCommand("快速处罚", "撤销", str("目标", "44"))), denied)
	if len(d.Changes)+len(d.Sent) != 0 {
		t.Fatal("history caused external writes")
	}
}

func TestOwnerReviewRejectsEarlierRestoreAttempt(t *testing.T) {
	h, d := workflowsFixture(t)
	h.call(trusted, targetMessage("远距送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"))), "有效 1 次")
	d.OnChange = func(community.Change) community.Outcome { return community.Unknown }
	revoke := func() {
		r := h.call(trusted, subCommand("快速处罚", "撤销", str("目标", "44")))
		expect(t, h.call(trusted, click(r.button("确认执行"))), "待核实")
	}
	review := func(result string) object {
		r := h.call(owner, subCommand("处罚核实", "确认", str("编号", "2"), str("结果", result), str("依据", "仅针对第一次请求")))
		expect(t, r, "第 1 次尝试")
		return click(r.button("确认执行"))
	}
	revoke()
	old := review("已生效")
	expect(t, h.call(owner, review("未生效")), "部分恢复")
	revoke()
	expect(t, h.call(owner, old), "操作状态已变化")
	expect(t, h.call(owner, subCommand("处罚核实", "待核实")), "第 2 次尝试")
	detail := h.call(owner, subCommand("快速处罚", "详情", str("编号", "1")))
	expect(t, detail, "第 2 次尝试")
	expect(t, detail, "第 1 次尝试 · 仅针对第一次请求")
	expect(t, detail, "当前有效 1 次")
	if len(d.Changes) != 3 {
		t.Fatal(d.Changes)
	}
}

func TestLinkedPunishmentWarnsWhenSourceHasNoLogs(t *testing.T) {
	h, d := workflowsFixture(t)
	source, peer := h.app.cfg.Guilds[10], h.app.cfg.Guilds[20]
	source.Group, source.Logs, source.Remove = "pair", nil, nil
	peer.Group, peer.Logs, peer.Remove = "pair", []community.ID{211}, []community.ID{27}
	h.app.cfg.Guilds[10], h.app.cfg.Guilds[20] = source, peer
	d.Members[sim.Pair{Guild: 20, User: 44}] = community.Member{Present: true, Roles: []community.ID{27}}
	d.Channels[211] = community.Channel{ID: 211, Guild: 20}
	h.call(trusted, targetMessage("远距送走", "44", false))
	r := h.call(trusted, form(h.form.CustomID, choice("third")))
	expect(t, r, "有效 1 次")
	expect(t, r, "未找到管理日志目标")
	expect(t, r, "人工留证")
	for _, msg := range d.Sent {
		if msg.Kind == "snapshot" || msg.Kind == "card" || msg.Channel == 211 {
			t.Fatal(msg)
		}
	}
}

func TestCancellationWarnsAboutUnlocatedEvidence(t *testing.T) {
	h, d := workflowsFixture(t)
	g := h.app.cfg.Guilds[10]
	g.Logs = []community.ID{111, 115}
	h.app.cfg.Guilds[10] = g
	d.Channels[115] = community.Channel{ID: 115, Guild: 10}
	d.OnSend = func(m community.Delivery) community.Receipt {
		if m.Kind == "snapshot" && m.Channel == 115 {
			return community.Receipt{Outcome: community.Unknown}
		}
		return community.Receipt{Outcome: community.Done, ID: community.ID(800 + len(d.Sent)), Snapshot: m.Kind == "snapshot"}
	}
	h.call(trusted, targetMessage("预约送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("third"), input("delay", "1m"))), "等待执行")
	r := h.call(trusted, subCommand("快速处罚", "取消预约", str("编号", "1")))
	canceled := h.call(trusted, click(r.button("确认执行")))
	expect(t, canceled, "已取消")
	expect(t, canceled, "原生快照 · 频道 <#115>")
	expect(t, canceled, "可能残留")
	if strings.Contains(canceled.Content, "https://") {
		t.Fatal(canceled.Content)
	}
	cleared := 0
	for _, msg := range d.Sent {
		if strings.HasPrefix(msg.Kind, "clear_") {
			cleared++
			if msg.Channel == 115 && msg.Kind == "clear_snapshot" {
				t.Fatal("tried to clear an unknown location")
			}
		}
	}
	if cleared != 3 {
		t.Fatal(d.Sent)
	}
}
