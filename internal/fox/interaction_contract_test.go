package fox

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"

	"fox-dayi-bot/internal/ocr"
	"fox-dayi-bot/templates"
)

// Check the actual disgo payload, including the custom serializer used only in modals.
func TestPenaltyModalWireAndRejectedSubmissions(t *testing.T) {
	h, d := workflowsFixture(t)
	for _, name := range []string{"愉悦送走", "远距送走", "预约送走"} {
		h.call(trusted, targetMessage(name, "44", false))
		var modal struct {
			Components []struct {
				Type      int
				Component struct {
					ID       string `json:"custom_id"`
					Type     int
					Min      int `json:"min_values"`
					Max      int `json:"max_values"`
					Required *bool
					Options  []struct {
						Label, Value string
						Default      bool
					}
				}
			}
		}
		if err := json.Unmarshal([]byte(h.formJSON), &modal); err != nil {
			t.Fatal(err)
		}
		want := []string{"reason", "custom", "weight"}
		if name == "预约送走" {
			want = append(want, "delay")
		}
		if len(modal.Components) != len(want) || strings.Contains(h.formJSON, `"disabled"`) {
			t.Fatal(h.formJSON)
		}
		for i, label := range modal.Components {
			c := label.Component
			if label.Type != int(discord.ComponentTypeLabel) || c.ID != want[i] || c.Required == nil || *c.Required != (c.ID != "custom") {
				t.Fatal(h.formJSON)
			}
		}
		m := modal.Components[0].Component
		options := map[string]string{"third": "违规第三方", "cloud": "付费云酒馆", "flush": "劝冲水", "custom": "自定义"}
		if m.Type != 3 || m.Min != 1 || m.Max != 1 || len(m.Options) != len(options) {
			t.Fatal(h.formJSON)
		}
		for _, o := range m.Options {
			if o.Label == "" || options[o.Value] != o.Label || o.Default != (o.Value == "third") {
				t.Fatal(h.formJSON)
			}
			delete(options, o.Value)
		}
	}
	for _, fields := range [][]object{
		{input("custom", "没有选择原因")},
		{{"type": 3, "custom_id": "reason", "values": []string{"third", "cloud"}}},
		{choice("invalid")}, {choice("custom"), input("custom", "  ")},
		{choice("custom"), input("custom", strings.Repeat("字", 501))},
	} {
		h.call(trusted, targetMessage("远距送走", "44", false))
		expect(t, h.call(trusted, form(h.form.CustomID, fields...)), "请选择")
	}
	h.call(trusted, targetMessage("愉悦送走", "44", false))
	r := h.call(trusted, form(h.form.CustomID, choice("custom"), input("custom", "撤消的原因")))
	expect(t, h.call(trusted, click(r.button("取消"))), "已关闭")
	expect(t, h.call(trusted, click(r.button("确认执行"))), expired)
	expect(t, h.call(trusted, subCommand("快速处罚", "历史", str("用户id", "44"))), "暂无")
	if len(d.Changes) != 0 || len(d.Sent) != 0 {
		t.Fatal("invalid or cancelled form changed roles or sent a notification")
	}
}

func TestPenaltyReasonRoutesExternalNotices(t *testing.T) {
	dir := t.TempDir()
	if !strings.HasPrefix(dir, filepath.Clean(os.TempDir())+string(os.PathSeparator)) {
		t.Fatal("test fixtures must stay in the temporary directory")
	}
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"third", "cloud", "flush", "custom"} {
		write("dm-"+key+".txt", "私信-"+key+" {{.Reason}} {{.Target}} {{.Actor}} {{.Time}} {{.Impact}}")
		// A stray public-custom must not turn into an explanation for free-form reasons.
		write("public-"+key+".txt", "说明-"+key)
	}
	for key, reason := range map[string]string{"third": "违规第三方", "cloud": "付费云酒馆", "flush": "劝冲水", "custom": "单独写的原因"} {
		t.Run(key, func(t *testing.T) {
			h, d := workflowsFixture(t)
			set, err := templates.Load(dir)
			if err != nil {
				t.Fatal(err)
			}
			h.app.jobs.mod.Templates = set
			h.call(trusted, targetMessage("愉悦送走", "44", false))
			r := h.call(trusted, form(h.form.CustomID, choice(key), input("custom", "  单独写的原因  ")))
			expect(t, r, "原因 · "+reason)
			if len(d.Changes) != 0 || len(d.Sent) != 0 {
				t.Fatal("pre-confirmation write")
			}
			expect(t, h.call(trusted, click(r.button("确认执行"))), "有效 1 次")
			var dm, public int
			for _, delivery := range d.Sent {
				switch delivery.Kind {
				case "dm":
					dm++
					if delivery.User != 44 || !strings.HasPrefix(delivery.Text, "私信-"+key+" "+reason+" 模拟成员 (44)") || !strings.Contains(delivery.Text, "10 / 17") {
						t.Fatal(delivery)
					}
				case "public":
					public++
					end := "原因 " + reason
					if key != "custom" {
						end += "\n说明-" + key
					}
					if delivery.Channel != 100 || !strings.HasSuffix(delivery.Text, end) {
						t.Fatal(delivery)
					}
				}
			}
			if public != 1 || dm != 1 || len(d.Changes) != 1 {
				t.Fatal(d.Sent, d.Changes)
			}
		})
	}
	write("dm-cloud.txt", `{{.Reason}} {{.Target}} {{.Actor}} {{.Time}} {{printf "%q" .Impact}}`)
	if _, err := templates.Load(dir); err != nil {
		t.Fatal("quoted impact", err)
	}
	for _, invalid := range []string{
		"缺少模板变量",
		"{{.Reason}} {{.Target}} {{.Actor}} {{.Time}} {{/* .Impact */}}",
		"{{.Reason}} {{.Target}} {{.Actor}} {{.Time}} {{if false}}{{.Impact}}{{end}}",
	} {
		write("dm-cloud.txt", invalid)
		if _, err := templates.Load(dir); err == nil || !strings.Contains(err.Error(), "dm-cloud.txt") {
			t.Fatal("invalid external template was not identified", err)
		}
	}
}

func TestHistorySelectorAndReadOnlyPagination(t *testing.T) {
	h, d := workflowsFixture(t)
	_, err := h.app.jobs.mod.DB.ExecContext(t.Context(), `INSERT INTO cases
		(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,updated_ms,source,serial) VALUES
		('44','0','0','0','0','legacy','','custom','[]','failed',0,0,'legacy.sync',0),
		('44','2','20','100','91','legacy','旧原因','custom','[]','revoked',500,500,'legacy.local',17)`)
	if err != nil {
		t.Fatal(err)
	}
	h.call(trusted, targetMessage("远距送走", "44", false))
	expect(t, h.call(trusted, form(h.form.CustomID, choice("flush"))), "有效 1 次")
	before := len(d.Sent)
	picker := object{"type": 6, "name": "用户", "value": "44"}
	selected := subCommand("快速处罚", "历史", picker)
	selected["resolved"] = object{"users": object{"44": object{"id": "44", "username": "模拟成员"}}}
	byID := h.call(trusted, subCommand("快速处罚", "历史", str("用户id", "44")))
	first := h.call(trusted, selected)
	if byID.Content != first.Content || strings.Index(first.Content, "记录 #3") > strings.Index(first.Content, "记录 #2") {
		t.Fatal(byID.Content, first.Content)
	}
	for _, want := range []string{"记录 #3", "记录 #2", "当前有效 1 次", "原序号 17", "已撤销", "服务器 20", "模拟成员 (44)", "远距", "劝冲水", "10 · 移除", "/10/100/88"} {
		expect(t, first, want)
	}
	last := h.call(trusted, click(first.button("下一页")))
	for _, want := range []string{"历史同步", "第 2 页", "记录 #1", "原序号 未记录", "原消息 · 未记录", "分服明细 · 未记录", "执行者 未记录"} {
		expect(t, last, want)
	}
	if h.call(trusted, click(last.button("上一页"))).Content != first.Content {
		t.Fatal("history changed on a read")
	}
	for _, r := range []wire{first, last} {
		for _, row := range r.Components {
			for _, b := range row.Buttons {
				if !slices.Contains([]string{"上一页", "下一页", "关闭"}, b.Label) {
					t.Fatal("unexpected history action", b.Label)
				}
			}
		}
	}
	detail := h.call(trusted, subCommand("快速处罚", "详情", str("编号", "3")))
	for _, want := range []string{"服务器 10", "移除项", "身份组 17", "已完成", "/10/100/88"} {
		expect(t, detail, want)
	}
	both := subCommand("快速处罚", "历史", picker, str("用户id", "45"))
	both["resolved"] = selected["resolved"]
	expect(t, h.call(trusted, both), "二选一")
	expect(t, h.call(member, selected), denied)
	if len(d.Sent) != before || len(d.Changes) != 1 {
		t.Fatal("read-only inspection caused a write")
	}
}

func TestInspectOnlySelectedMessageAndImages(t *testing.T) {
	h := setup(t)
	var fetched []string
	h.app.ocr = ocr.New(2, func(_ context.Context, a discord.Attachment, _ int) ([]byte, error) {
		fetched = append(fetched, a.Filename)
		return []byte("ok"), nil
	}, func(context.Context, []byte) (ocr.Reading, error) {
		return ocr.Reading{Text: "ocr.example.org"}, nil
	})
	r := h.call(trusted, inspectMessage("201", object{
		"content":            "body.example.org \n" + "```\ncode.example.org\n```",
		"embeds":             []object{{"author": object{"url": "https://embed.example.org/path"}, "footer": object{"text": "footer.example.org"}}},
		"referenced_message": object{"content": "skip.example.org", "attachments": []object{{"filename": "reference.png"}}},
		"attachments": []object{
			{"filename": "a.json", "url": "https://skip.example.org/a.json"},
			{"filename": "b.mp4", "url": "https://skip.example.org/b.mp4"},
			{"filename": "c.txt", "url": "https://skip.example.org/c.txt"},
			{"filename": "target.png"},
		},
	}))
	for _, host := range []string{"body", "code", "embed", "footer", "ocr"} {
		expect(t, r, host+".example.org")
	}
	if !slices.Equal(fetched, []string{"target.png"}) || strings.Contains(r.Content, "skip.example.org") || len(h.calls) != 0 {
		t.Fatal(fetched, r.Content, h.calls)
	}
}

func TestOwnerSpeechPlainPayload(t *testing.T) {
	h := setup(t)
	h.onRequest = func(r request) (int, string) {
		if r.method != "POST" || r.path != "/channels/100/messages" {
			t.Fatalf("unexpected request %s %s", r.method, r.path)
		}
		return 200, `{"id":"335","channel_id":"100","author":{"id":"99"}}`
	}
	const text = "  **文本**\n<@44> <@&17> @everyone  "
	expect(t, h.call(owner, slash("说话", str("正文", text))), "已发送")
	if len(h.calls) != 1 || h.formJSON != "" {
		t.Fatal(h.calls)
	}
	var body object
	if err := json.Unmarshal([]byte(h.calls[0].body), &body); err != nil {
		t.Fatal(err)
	}
	if body["content"] != text {
		t.Fatal(body)
	}
	for _, key := range []string{"embeds", "components", "attachments", "message_reference"} {
		if _, ok := body[key]; ok {
			t.Fatal("unexpected field", key, body)
		}
	}
	var sent struct {
		Mentions struct{ Parse []string } `json:"allowed_mentions"`
	}
	if err := json.Unmarshal([]byte(h.calls[0].body), &sent); err != nil {
		t.Fatal(err)
	}
	slices.Sort(sent.Mentions.Parse)
	if !slices.Equal(sent.Mentions.Parse, []string{"everyone", "roles", "users"}) {
		t.Fatal(sent)
	}
}
