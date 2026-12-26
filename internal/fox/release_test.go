package fox

import (
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
)

func TestReleaseRecallNeverFallsBack(t *testing.T) {
	for _, outcome := range []community.Outcome{community.Failed, community.Unknown} {
		t.Run(string(outcome), func(t *testing.T) {
			h, d := workflowsFixture(t)
			h.openBroadcast(owner)
			h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "第一轮成功"), input("when", "1")))
			if len(d.Sent) != 1 {
				t.Fatal("missing initial delivery")
			}
			d.OnSend = func(community.Delivery) community.Receipt {
				return community.Receipt{Outcome: outcome}
			}
			h.at = h.at.Add(time.Minute)
			work, err := h.app.jobs.bc.Claim(t.Context(), h.at)
			if err != nil || work == nil {
				t.Fatal(err)
			}
			if err := work(t.Context()); err != nil {
				t.Fatal(err)
			}
			status := h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
			check := h.call(owner, click(status.button("撤回广播消息")))
			expect(t, check, "没有可撤回")
			if check.button("确认撤回并暂停") != "" {
				t.Fatal("older messages were offered for recall")
			}
		})
	}
}

func TestReleaseEditAcrossScheduledTick(t *testing.T) {
	h, d := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "旧内容"), input("when", "1")))
	expect(t, h.call(owner, click(r.button("编辑"))), "编辑广播")
	edit := h.form.CustomID
	h.at = h.at.Add(time.Minute)
	work, err := h.app.jobs.bc.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if err = work(t.Context()); err != nil {
		t.Fatal(err)
	}
	r = h.call(owner, form(edit, input("targets", "101"), input("body", "新内容"), input("when", "2")))
	expect(t, r, "新内容")
	if len(d.Sent) != 2 {
		t.Fatal("editing must not send an additional message")
	}
}

func TestReleaseEditDoesNotOverwriteNewerBody(t *testing.T) {
	h, _ := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "旧内容"), input("when", "1")))
	expect(t, h.call(owner, click(r.button("编辑"))), "编辑广播")
	older := h.form.CustomID
	r = h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
	expect(t, h.call(owner, click(r.button("编辑"))), "编辑广播")
	r = h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "已生效"), input("when", "2")))
	expect(t, r, "已生效")
	r = h.call(owner, form(older, input("targets", "101"), input("body", "过期修改"), input("when", "1")))
	expect(t, r, "操作状态已变化")
	r = h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
	expect(t, r, "已生效")
}
