package fox

import (
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
)

func TestChooseFirstAndSendNow(t *testing.T) {
	for _, when := range []string{"10", "2027-01-02 00:09"} {
		t.Run(when, func(t *testing.T) {
			h, d := workflowsFixture(t)
			h.at = time.Date(2027, 1, 1, 15, 59, 0, 0, time.UTC)
			h.openBroadcast(owner)
			if when == "10" && !strings.Contains(h.formJSON, "先等一个周期") {
				t.Error("missing delayed first send option")
			}
			r := h.call(owner, form(h.form.CustomID, input("targets", "101,100"), input("body", "计划"), input("when", when), object{"type": 3, "custom_id": "first", "values": []string{"wait"}}))
			if len(d.Sent) != 0 || r.button("立即发送") == "" {
				t.Fatalf("sent %d, detail=%v", len(d.Sent), r)
			}
			h.at = h.at.Add(time.Minute)
			press := click(r.button("立即发送"))
			expect(t, h.call(trusted, press), "只有发起人")
			d.OnSend = func(msg community.Delivery) community.Receipt {
				if msg.Channel == 101 {
					return community.Receipt{Outcome: community.Unknown}
				}
				return community.Receipt{Outcome: community.Done, ID: 88}
			}
			sent := h.call(owner, press)
			expect(t, sent, "手动")
			expect(t, sent, "结果待核对")
			expect(t, sent, "101")
			expect(t, h.call(owner, press), expired)
			bc := h.app.jobs.bc
			due, err := bc.Next(t.Context())
			if err != nil || !due.Equal(h.at.Add(9*time.Minute)) || len(d.Sent) != 2 {
				t.Fatal(due, err, len(d.Sent))
			}
			h.at = due
			run, err := bc.Claim(t.Context(), due)
			if err != nil || run == nil {
				t.Fatal(err)
			}
			if err := run(t.Context()); err != nil || len(d.Sent) != 4 {
				t.Fatal(err, len(d.Sent))
			}
			records := h.call(owner, subCommand("定时广播", "投递", str("编号", "1")))
			expect(t, records, "计划")
			expect(t, records, "手动")
		})
	}
}

func TestBroadcastRejectsInvalidFirstChoice(t *testing.T) {
	h, d := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "稍后发"), input("when", "10"), object{"type": 3, "custom_id": "first", "values": []string{"other"}}))
	expect(t, r, "重新选择循环首发")
	if len(d.Sent) != 0 {
		t.Fatal(d.Sent)
	}
}

func TestOldPanelCannotSendEditedBroadcast(t *testing.T) {
	h, d := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "原内容"), input("when", "10")))
	old := click(r.button("立即发送"))
	expect(t, h.call(owner, click(r.button("编辑"))), "编辑广播")
	expect(t, h.call(owner, form(h.form.CustomID, input("targets", "100"), input("body", "新内容"), input("when", "10"))), "新内容")
	expect(t, h.call(owner, old), "操作状态已变化")
	if len(d.Sent) != 1 {
		t.Fatal(d.Sent)
	}
}

func TestBroadcastDeleteConfirmation(t *testing.T) {
	h, d := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "删除测试"), input("when", "10")))
	if r.button("删除") == "" {
		t.Fatal("no delete action")
	}
	ask := h.call(owner, click(r.button("删除")))
	expect(t, h.call(owner, click(ask.button("保留任务"))), "已关闭")
	r = h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
	ask = h.call(owner, click(r.button("删除")))
	expect(t, h.call(owner, click(ask.button("确认删除广播"))), "已删除")
	expect(t, h.call(owner, subCommand("定时广播", "面板")), "暂无匹配")
	if next, err := h.app.jobs.bc.Next(t.Context()); err != nil || !next.IsZero() || len(d.Sent) != 1 {
		t.Fatal(next, err, len(d.Sent))
	}
}
