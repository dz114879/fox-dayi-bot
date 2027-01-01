package fox

import (
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/view"
	"fox-dayi-bot/templates"
)

func (h *harness) settingsPath(who actorInfo, path ...string) wire {
	h.t.Helper()
	r := h.call(who, subCommand("快速处罚", "配置"))
	for _, name := range path {
		if r.button(name) == "" {
			h.t.Fatalf("%q not in %s", name, r.Content)
		}
		r = h.call(who, click(r.button(name)))
	}
	return r
}
func (h *harness) submitSettings(who actorInfo, fields ...object) wire {
	h.t.Helper()
	return h.call(who, rawForm(h.form.CustomID, fields...))
}
func TestSettingsSharedRevisionAndEvidence(t *testing.T) {
	h, d := delegatedFixture(t)
	other := actorInfo{"4", "20", "200", nil}
	expect(t, h.settingsPath(member), denied)
	expect(t, h.settingsPath(trusted, "私信小作文", "第三方 API", "停用"), "假插头")
	h.settingsPath(other, "私信小作文", "第三方 API", "编辑")
	old := h.submitSettings(other, input("name", "旧面板"), input("body", "旧文"))
	h.settingsPath(role, "私信小作文", "第三方 API", "编辑")
	if !strings.Contains(h.formJSON, "第三方 API演练正文") {
		t.Fatal(h.formJSON)
	}
	body := "**新正文**\n@everyone\nhttps://example.org/a?b=1\n"
	r := h.submitSettings(role, input("name", "付费云酒馆"), input("body", body))
	expect(t, r, "唯一名称")
	h.call(role, click(r.button("重新编辑")))
	if !strings.Contains(h.formJSON, "新正文") {
		t.Fatal(h.formJSON)
	}
	r = h.submitSettings(role, input("name", "新名称"), input("body", body))
	expect(t, r, "假插头")
	expect(t, r, body)
	save := click(r.button("确认保存"))
	expect(t, h.call(member, save), denied)
	expect(t, h.call(owner, save), "只有发起人")
	expect(t, h.call(role, save), "已保存")
	expect(t, h.call(role, save), expired)
	expect(t, h.call(other, click(old.button("确认保存"))), "配置已变化")
	expect(t, h.settingsPath(other, "私信小作文", "新名称"), body)
	if len(d.Sent) != 1 {
		t.Fatal(d.Sent)
	}
	log := d.Sent[0]
	if log.Kind != "notice_log" || log.Channel != 211 || log.Guild != 20 || len(log.Files) != 2 || log.Files[0].Text != "第三方 API演练正文" || log.Files[1].Text != body || strings.Contains(log.Text, body) || !strings.Contains(log.Text, "<@3>") {
		t.Fatal(log)
	}
	h.settingsPath(other, "私信小作文", "新名称", "编辑")
	r = h.submitSettings(other, input("name", "新名称"), input("body", body))
	expect(t, h.call(other, click(r.button("确认保存"))), "没有实际变化")
	h.settingsPath(trusted, "私信小作文", "新名称", "编辑")
	r = h.submitSettings(trusted, input("name", "新名称"), input("body", "第二次"))
	expect(t, h.call(trusted, click(r.button("确认保存"))), "已保存")
	if len(d.Sent) != 2 || d.Sent[1].Files[0].Text != body || d.Sent[1].Files[1].Text != "第二次" {
		t.Fatal(d.Sent)
	}
	var n int
	if err := h.app.store.DB().QueryRow("SELECT count(*) FROM notice_audit WHERE payload IS NULL").Scan(&n); err != nil || n != 2 {
		t.Fatal(err, n)
	}
}
func TestSettingsReasonGraph(t *testing.T) {
	h, d := workflowsFixture(t)
	save := func(r wire) { t.Helper(); expect(t, h.call(trusted, click(r.button("确认保存"))), "已保存") }
	h.settingsPath(trusted, "私信小作文", "新增私信小作文")
	save(h.submitSettings(trusted, input("name", "共用正文"), input("body", "新教育文")))
	for _, name := range []string{"原因甲", "原因乙"} {
		h.settingsPath(trusted, "处罚原因", "新增处罚原因")
		save(h.submitSettings(trusted, input("name", name), pick("binding", "essay-2")))
	}
	expect(t, h.settingsPath(trusted, "私信小作文", "共用正文", "停用"), "原因甲、原因乙")
	for _, op := range []string{"上移", "设为默认"} {
		save(h.settingsPath(trusted, "处罚原因", "原因甲", op))
	}
	expect(t, h.settingsPath(trusted, "处罚原因", "原因甲", "停用"), "默认原因")
	h.settingsPath(trusted, "处罚原因", "下一页", "原因乙", "编辑")
	save(h.submitSettings(trusted, input("name", "原因乙"), pick("binding", "cloud")))
	save(h.settingsPath(trusted, "处罚原因", "下一页", "原因乙", "停用"))
	save(h.settingsPath(trusted, "处罚原因", "下一页", "[已停用] 原因乙", "恢复"))
	c, err := templates.Load(t.Context(), h.app.store.DB())
	if err != nil || c.Default != "reason-3" || c.Reasons[3].Essay != "essay-2" || c.Reasons[5].Essay != "cloud" || c.Reasons[6].ID != "custom" {
		t.Fatal(c, err)
	}
	if len(d.Sent) != 8 || len(d.Sent[0].Files) != 1 {
		t.Fatal(d.Sent)
	}
	for _, log := range d.Sent[1:] {
		if len(log.Files) != 0 {
			t.Fatal(log)
		}
	}
	msg := targetMessage("愉悦送走", "44", false)
	msg["resolved"].(object)["messages"].(object)["88"].(object)["channel_id"] = "200"
	h.call(actorInfo{"4", "20", "200", nil}, msg)
	if !strings.Contains(h.formJSON, "共用正文") || !strings.Contains(h.formJSON, "原因甲") {
		t.Fatal(h.formJSON)
	}
}
func TestSettingsSimulationAndFailedLog(t *testing.T) {
	h, d := workflowsFixture(t)
	h.settingsPath(trusted, "公开说明", "通用公开说明")
	r := h.submitSettings(trusted, input("body", strings.Repeat("文", 1800)))
	expect(t, r, "超过 2000")
	h.call(trusted, click(r.button("重新编辑")))
	if !strings.Contains(h.formJSON, strings.Repeat("文", 1800)) {
		t.Fatal("lost input")
	}
	r = h.submitSettings(trusted, input("body", "说明"))
	expect(t, h.call(trusted, click(r.button("放弃"))), "放弃")
	h.settingsPath(trusted, "通用私信设置", "规则与申诉说明")
	long := strings.Repeat("🦊", 2000)
	r = h.submitSettings(trusted, input("body", long))
	if len(d.Sent) > 0 {
		t.Fatal(d.Sent)
	}
	d.OnSend = func(m community.Delivery) community.Receipt { return community.Receipt{Outcome: community.Unknown} }
	r = h.call(trusted, click(r.button("确认保存")))
	expect(t, r, "已保存")
	expect(t, r, "111（结果未知）")
	if err := h.app.jobs.mod.ResumePending(t.Context()); err != nil || len(d.Sent) != 1 {
		t.Fatal(err, d.Sent)
	}
	r = h.settingsPath(trusted, "模拟预览")
	expect(t, r, "模拟公告")
	r = h.call(trusted, click(r.button("下一页")))
	expect(t, r, "模拟私信")
	d.OnSend = nil
	test := click(r.button("发送测试私信给我"))
	expect(t, h.call(owner, test), "只有发起人")
	expect(t, h.call(trusted, test), "已向你发送")
	expect(t, h.call(trusted, test), expired)
	var text string
	for _, m := range d.Sent[1:] {
		if m.Kind != "dm" || m.User != 2 || view.Units(m.Text) > 2000 {
			t.Fatal(m)
		}
		text += m.Text
	}
	if !strings.Contains(text, long) || !strings.Contains(text, "模拟测试") || len(d.Changes) != 0 {
		t.Fatal("unexpected simulation")
	}
	var n int
	if err := h.app.store.DB().QueryRow("SELECT count(*) FROM cases").Scan(&n); err != nil || n != 0 {
		t.Fatal(err, n)
	}
	r = h.settingsPath(role, "模拟预览")
	h.at = h.at.Add(11 * time.Minute)
	expect(t, h.call(role, click(r.button("发送测试私信给我"))), expired)
}
func TestSettingsLogInterruptedAfterCommit(t *testing.T) {
	h, d := workflowsFixture(t)
	db := h.app.store.DB()
	if _, err := db.Exec(`CREATE TEMP TRIGGER interrupt_log BEFORE UPDATE ON deliveries
		WHEN NEW.kind='notice_log' AND NEW.state='intent' BEGIN SELECT RAISE(ABORT,'claim interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	h.settingsPath(trusted, "公开说明", "通用公开说明")
	preview := h.submitSettings(trusted, input("body", "新说明"))
	r := h.call(trusted, click(preview.button("确认保存")))
	for _, text := range []string{"已保存", "111（待投递）", "日志处理异常", "#2", "无需重复保存"} {
		expect(t, r, text)
	}
	if len(d.Sent) != 0 || strings.Contains(r.Content, "claim interrupted") {
		t.Fatal("failed claim must not send or expose the database error")
	}
	if _, err := db.Exec(`DROP TRIGGER interrupt_log`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.app.jobs.mod.ResumePending(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	c, err := h.app.jobs.mod.NoticeCatalog(t.Context())
	if err != nil || c.Revision != 2 || c.Public != "新说明" || len(d.Sent) != 1 || d.Sent[0].Kind != "notice_log" {
		t.Fatal(err, c.Revision, len(d.Sent))
	}
}

func TestSettingsSaveRollback(t *testing.T) {
	h, d := workflowsFixture(t)
	h.settingsPath(trusted, "公开说明", "假插头")
	r := h.submitSettings(trusted, input("body", "专属"))
	db := h.app.store.DB()
	if _, err := db.Exec(`CREATE TRIGGER broken BEFORE INSERT ON notice_audit BEGIN SELECT RAISE(ABORT,'abort'); END`); err != nil {
		t.Fatal(err)
	}
	expect(t, h.call(trusted, click(r.button("确认保存"))), "保存失败")
	if c, err := templates.Load(t.Context(), db); err != nil || c.Revision != 1 || len(d.Sent) != 0 {
		t.Fatal(err, c, d.Sent)
	}
}
