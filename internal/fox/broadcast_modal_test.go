package fox

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/view"
)

func TestBroadcastDirectModal(t *testing.T) {
	h, d := workflowsFixture(t)
	commands, err := json.Marshal(Commands())
	if err != nil || strings.Contains(string(commands), `"name":"子区"`) {
		t.Fatal("obsolete subcommand option", err)
	}
	h.openBroadcast(owner)
	if len(h.calls) != 0 || strings.Contains(h.formJSON, "subchannel") || strings.Contains(h.formJSON, "threadQuery") || strings.Contains(h.formJSON, `"disabled"`) || !strings.Contains(h.formJSON, "北京时间") {
		t.Fatal(h.formJSON)
	}
	var m struct {
		Components []json.RawMessage `json:"components"`
	}
	if json.Unmarshal([]byte(h.formJSON), &m) != nil || len(m.Components) != 5 ||
		!strings.Contains(string(m.Components[0]), `"required":false`) ||
		!strings.Contains(string(m.Components[0]), `"min_values":0`) ||
		!strings.Contains(string(m.Components[1]), `"custom_id":"targets"`) ||
		!strings.Contains(string(m.Components[1]), `"value":"100"`) {
		t.Fatal(h.formJSON)
	}
	panel := h.call(owner, subCommand("定时广播", "面板"))
	expect(t, h.call(owner, click(panel.button("新增"))), "新增广播")
	var panelModal struct {
		Components []json.RawMessage `json:"components"`
	}
	if json.Unmarshal([]byte(h.formJSON), &panelModal) != nil || len(panelModal.Components) != len(m.Components) {
		t.Fatal("different create forms")
	}
	for i := range m.Components {
		if string(m.Components[i]) != string(panelModal.Components[i]) {
			t.Fatal("different inputs")
		}
	}
	expect(t, h.call(owner, form(h.form.CustomID, channelInput(), input("targets", "100"), input("body", "默认频道"), input("when", "1"))), "投递成功 1")
	open := subCommand("定时广播", "创建", object{"name": "频道", "value": "101", "type": 7})
	open["resolved"] = object{"channels": object{"101": object{"id": "101", "type": 0, "guild_id": "10"}}}
	h.call(owner, open)
	if !strings.Contains(h.formJSON, `"id":"101"`) || !strings.Contains(h.formJSON, `"value":"100"`) {
		t.Fatal(h.formJSON)
	}
	expect(t, h.call(owner, form(h.form.CustomID, channelInput("101"), input("targets", "100"), input("body", "另选频道"), input("when", "1"))), "投递成功 1")
	if len(d.Sent) != 2 || d.Sent[0].Channel != 100 || d.Sent[1].Channel != 101 {
		t.Fatal("unchanged default should not receive copies when another target is chosen", d.Sent)
	}
}

func TestBroadcastThreadOrigin(t *testing.T) {
	h, d := workflowsFixture(t)
	d.Channels[201] = community.Channel{ID: 201, Guild: 10}
	raw, err := json.Marshal(object{
		"id": "891", "application_id": "99", "version": 1, "type": 2, "token": "test", "guild_id": "10",
		"channel": object{"id": "201", "parent_id": "100", "guild_id": "10", "type": 11},
		"member":  object{"user": object{"id": "1"}, "roles": []string{}}, "data": subCommand("定时广播", "创建"),
	})
	if err != nil {
		t.Fatal(err)
	}
	i, err := discord.UnmarshalInteraction(raw)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	err = h.app.Handle(t.Context(), &events.InteractionCreate{Interaction: i, Respond: func(typ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		m, ok := data.(discord.ModalCreate)
		b, err := json.Marshal(m)
		if typ != discord.InteractionResponseTypeModal || !ok || err != nil || !strings.Contains(string(b), `"value":"201"`) || strings.Contains(string(b), `"value":"100"`) {
			t.Fatal("wrong thread default", err, string(b))
		}
		id = m.CustomID
		return nil
	}})
	if err != nil || id == "" || len(h.calls) != 0 {
		t.Fatal(err, id)
	}
	a := owner
	a.channel = "201"
	expect(t, h.call(a, form(id, input("targets", "201"), input("body", "仅子区"), input("when", "30"))), "投递成功 1")
	if len(d.Sent) != 1 || d.Sent[0].Channel != 201 {
		t.Fatal("thread was replaced by parent", d.Sent)
	}
}

func TestBroadcastManualTargets(t *testing.T) {
	h, d := workflowsFixture(t)
	d.Channels[201] = community.Channel{ID: 201, Guild: 10}
	d.Channels[301] = community.Channel{ID: 301, Guild: 20}
	submit := func(actor actorInfo, text string, channels ...string) wire {
		h.openBroadcast(actor)
		return h.call(actor, form(h.form.CustomID, channelInput(channels...), input("targets", text), input("body", "多目标"), input("when", "10")))
	}
	expect(t, submit(owner, ""), "请选频道")
	expect(t, submit(owner, "201,abc", "101"), "有效的频道")
	expect(t, submit(owner, "201,301", "101"), denied)
	expect(t, submit(trusted, "201"), denied)
	if len(d.Sent) != 0 {
		t.Fatal("partial delivery", d.Sent)
	}
	expect(t, submit(owner, "201, 101，201、100", "101"), "投递成功 3")
	got := map[community.ID]int{}
	for _, msg := range d.Sent {
		got[msg.Channel]++
	}
	if got[100] != 1 || got[101] != 1 || got[201] != 1 || len(got) != 3 {
		t.Fatal(got)
	}
}

func TestBroadcastOnceAndRecall(t *testing.T) {
	h, d := workflowsFixture(t)
	h.at = time.Date(2027, 1, 1, 15, 59, 0, 0, time.UTC)
	ctx := t.Context()
	submit := func(when string) wire {
		return h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "跨日单次"), input("when", when)))
	}
	for _, when := range []string{"2027-01-01 23:59", "2027-01-01 23:58", "2027-02-29 00:00", "2027-01-02 24:00", "0", "-1", "10.1"} {
		h.openBroadcast(owner)
		expect(t, submit(when), "北京时间")
	}
	h.openBroadcast(owner)
	first := submit("2027-01-02 00:00")
	expect(t, first, "单次 · 2027-01-02 00:00")
	expect(t, h.call(owner, click(first.button("编辑"))), "编辑广播")
	if !strings.Contains(h.formJSON, `"value":"2027-01-02 00:00"`) {
		t.Fatal(h.formJSON)
	}
	expect(t, submit("2027-01-02 00:01"), "单次 · 2027-01-02 00:01")
	h.at = h.at.Add(time.Minute)
	if _, err := h.app.attach(ctx, d, config.Workflows{Broadcast: true}, nil, true); err != nil {
		t.Fatal(err)
	}
	bc := h.app.jobs.bc
	if next, err := bc.Next(ctx); err != nil || !next.Equal(h.at.Add(time.Minute)) {
		t.Fatal(next, err)
	}
	if work, err := bc.Claim(ctx, h.at); err != nil || work != nil || len(d.Sent) != 0 {
		t.Fatal("early send", err, d.Sent)
	}
	h.at = h.at.Add(time.Minute)
	work, err := bc.Claim(ctx, h.at)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if err = work(ctx); err != nil || len(d.Sent) != 1 || d.Sent[0].Channel != 101 {
		t.Fatal(err, d.Sent)
	}
	if again, err := bc.Claim(ctx, h.at.Add(time.Hour)); err != nil || again != nil {
		t.Fatal("duplicate send", err)
	}
	end := h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
	expect(t, end, "已结束")
	if end.button("恢复") != "" || end.button("取消广播") != "" || end.button("编辑") != "" {
		t.Fatal(end)
	}
	check := h.call(owner, click(end.button("撤回广播消息")))
	expect(t, check, "任务保持已结束")
	n := 0
	h.onRequest = func(req request) (int, string) {
		switch req.method + " " + req.path {
		case "GET /channels/101":
			return 200, `{"id":"101","type":0,"guild_id":"10"}`
		case "GET /channels/101/messages/9001":
			return 200, `{"id":"9001","channel_id":"101","author":{"id":"99","bot":true}}`
		case "DELETE /channels/101/messages/9001":
			n++
			return 204, ""
		}
		t.Fatalf("wrong target %v", req)
		return 500, ""
	}
	r := h.call(owner, click(check.button("确认撤回消息")))
	expect(t, r, "已撤回 1 条")
	expect(t, r, "已结束")
	if n != 1 || strings.Contains(r.Content, "手动恢复") {
		t.Fatal(n, r)
	}
}

func TestBroadcastOnceMissedOrCancelled(t *testing.T) {
	for _, action := range []string{"取消", "停机", "暂停"} {
		t.Run(action, func(t *testing.T) {
			h, d := workflowsFixture(t)
			h.at = time.Date(2027, 1, 1, 15, 59, 0, 0, time.UTC)
			h.openBroadcast(owner)
			r := h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "计划"), input("when", "2027-01-02 00:00")))
			expect(t, r, "单次")
			switch action {
			case "取消":
				check := h.call(owner, subCommand("定时广播", "取消", str("编号", "1")))
				expect(t, h.call(owner, click(check.button("确认取消广播"))), "已取消广播")
			case "暂停":
				r = h.call(owner, click(r.button("暂停")))
				expect(t, r, "已暂停")
			}
			h.at = h.at.Add(2 * time.Minute)
			if action == "停机" {
				if _, err := h.app.attach(t.Context(), d, config.Workflows{Broadcast: true}, nil, true); err != nil {
					t.Fatal(err)
				}
			}
			if action == "暂停" {
				expect(t, h.call(owner, click(r.button("恢复"))), "已结束")
			}
			if work, err := h.app.jobs.bc.Claim(t.Context(), h.at); err != nil || work != nil || len(d.Sent) != 0 {
				t.Fatal("missed job replayed", err, d.Sent)
			}
			expect(t, h.call(owner, subCommand("定时广播", "状态", str("编号", "1"))), "已结束")
		})
	}
}

func TestCancelBroadcast(t *testing.T) {
	h, d := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "停止测试"), input("when", "1")))
	if r.button("取消广播") == "" {
		t.Fatal(r)
	}
	cmd := subCommand("定时广播", "取消", str("编号", "1"))
	expect(t, h.call(trusted, cmd), denied)
	expect(t, h.call(member, cmd), denied)
	search := subCommand("定时广播", "取消", object{"type": 3, "name": "编号", "focused": true, "value": "停止"})
	if got := h.choices(owner, search); len(got) != 1 || got[0].(discord.AutocompleteChoiceString).Value != "1" {
		t.Fatal("owner broadcast choices", got)
	}
	all := subCommand("定时广播", "取消", object{"type": 3, "name": "编号", "focused": true, "value": ""})
	if got := h.choices(trusted, all); len(got) != 0 {
		t.Fatal("other author's broadcast exposed", got)
	}
	check := h.call(owner, cmd)
	expect(t, check, "取消广播 #1")
	expect(t, h.call(owner, click(check.button("保留任务"))), "已关闭")
	check = h.call(owner, subCommand("定时广播", "取消", str("编号", "停止")))
	confirm := click(check.button("确认取消广播"))
	expect(t, h.call(trusted, confirm), "只有发起人")
	h.at = h.at.Add(time.Minute)
	work, err := h.app.jobs.bc.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal("cancelled before confirmation", err)
	}
	if err := work(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, h.call(owner, confirm), "已取消广播 #1")
	expect(t, h.call(owner, confirm), expired)
	expect(t, h.call(owner, cmd), "已结束")
	if got := h.choices(owner, all); len(got) != 0 {
		t.Fatal("cancelled job still suggested", got)
	}
	expect(t, h.call(owner, subCommand("定时广播", "投递", str("编号", "1"))), "投递完成")
	h.at = h.at.Add(time.Hour)
	if work, err = h.app.jobs.bc.Claim(t.Context(), h.at); err != nil || work != nil || len(d.Sent) != 2 {
		t.Fatal("sent after cancellation", err, len(d.Sent))
	}
}
func TestCancelRefusesChangedBroadcast(t *testing.T) {
	h, _ := workflowsFixture(t)
	h.openBroadcast(owner)
	detail := h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "原内容"), input("when", "2")))
	check := h.call(owner, click(detail.button("取消广播")))
	detail = h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
	expect(t, h.call(owner, click(detail.button("编辑"))), "编辑广播")
	updated := h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "修改内容"), input("when", "2")))
	expect(t, updated, "修改内容")
	expect(t, h.call(owner, click(check.button("确认取消广播"))), "操作状态已变化")
	paused := h.call(owner, click(updated.button("暂停")))
	check = h.call(owner, click(paused.button("取消广播")))
	expect(t, h.call(owner, click(check.button("确认取消广播"))), "已取消广播 #1")
}

func TestRecallLatestAndPause(t *testing.T) {
	h, d := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "检查撤回"), input("when", "1")))
	if r.button("撤回广播消息") == "" {
		t.Fatal(r)
	}
	check := h.call(owner, click(r.button("撤回广播消息")))
	expect(t, check, "最近一轮 #1")
	confirm := click(check.button("确认撤回并暂停"))
	expect(t, h.call(trusted, confirm), "只有发起人")
	h.at = h.at.Add(time.Minute)
	work, err := h.app.jobs.bc.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if err = work(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, h.call(owner, confirm), "已变化")
	status := subCommand("定时广播", "状态", str("编号", "1"))
	r = h.call(owner, status)
	check = h.call(owner, click(r.button("撤回广播消息")))
	expect(t, check, "最近一轮 #2")
	n := 0
	h.onRequest = func(req request) (int, string) {
		switch req.method + " " + req.path {
		case "GET /channels/101":
			return 200, `{"id":"101","type":0,"guild_id":"10"}`
		case "GET /channels/101/messages/9002":
			return 200, `{"id":"9002","channel_id":"101","author":{"id":"99","bot":true}}`
		case "DELETE /channels/101/messages/9002":
			if next, err := h.app.jobs.bc.Next(t.Context()); err != nil || !next.IsZero() {
				t.Fatal("delete before pause")
			}
			n++
			return 204, ""
		}
		t.Fatalf("unexpected call %s %s", req.method, req.path)
		return 500, ""
	}
	confirm = click(check.button("确认撤回并暂停"))
	r = h.call(owner, confirm)
	expect(t, r, "已撤回 1 条")
	expect(t, r, "已暂停")
	expect(t, h.call(owner, confirm), expired)
	expect(t, h.call(owner, click(r.button("撤回广播消息"))), "没有可撤回")
	expect(t, h.call(owner, subCommand("定时广播", "投递", str("编号", "1"))), "消息已撤回")
	r = h.call(owner, status)
	h.call(owner, click(r.button("编辑")))
	r = h.call(owner, form(h.form.CustomID, input("targets", "101"), input("body", "更正"), input("when", "2")))
	expect(t, r, "已暂停")
	expect(t, h.call(owner, click(r.button("恢复"))), "运行中")
	if n != 1 || len(d.Sent) != 2 {
		t.Fatal(n, len(d.Sent))
	}
}
func TestRecallNeverDeletesForeignMessage(t *testing.T) {
	h, _ := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", "测试"), input("when", "1")))
	check := h.call(owner, click(r.button("撤回广播消息")))
	h.onRequest = func(req request) (int, string) {
		switch req.method + " " + req.path {
		case "GET /channels/101":
			return 200, `{"id":"101","type":0,"guild_id":"10"}`
		case "GET /channels/101/messages/9001":
			return 200, `{"id":"9001","channel_id":"101","author":{"id":"111"}}`
		}
		t.Fatal(req.method, req.path)
		return 500, ""
	}
	r = h.call(owner, click(check.button("确认撤回并暂停")))
	expect(t, r, "已撤回 0 条，未确认 1 条")
	expect(t, r, "已暂停")
}

func TestFullBroadcastAndRecallPages(t *testing.T) {
	for _, n := range []int{70, 71, 100} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			h, d := workflowsFixture(t)
			ids := make([]string, n)
			for i := range ids {
				id := community.ID(10_000_000_000_000_000_000) + community.ID(i)
				ids[i] = id.String()
				d.Channels[id] = community.Channel{Guild: 10, ID: id}
			}
			body := strings.Repeat("🦊", 945) + "\n**末尾**\n完成"
			if view.Units(body) != 1900 {
				t.Fatal(view.Units(body))
			}
			h.openBroadcast(owner)
			r := h.call(owner, form(h.form.CustomID, input("targets", strings.Join(ids, ",")), input("body", body), input("when", "1")))
			expect(t, r, fmt.Sprintf("投递成功 %d", n))
			if len(d.Sent) != n {
				t.Fatal("delivery count", len(d.Sent))
			}
			inspect := click(r.button("查看完整内容"))
			expect(t, h.call(trusted, inspect), "只有发起人")
			r = h.call(owner, inspect)
			expect(t, r, body)
			if view.Units(r.Content) > 2000 {
				t.Fatal("oversize body")
			}
			checkPages := func(page wire, recall bool) wire {
				var all strings.Builder
				for i := 0; ; i++ {
					if view.Units(page.Content) > 2000 || i >= n || len(page.Components) != 1 || len(page.Components[0].Buttons) > 5 {
						t.Fatal("bad page", i)
					}
					if recall {
						expect(t, page, fmt.Sprintf("一次确认撤回全部 %d 条", n))
						if page.button("确认撤回并暂停") == "" {
							t.Fatal("lost confirmation")
						}
					}
					all.WriteString(page.Content)
					if page.button("下一页") == "" {
						break
					}
					page = h.call(owner, click(page.button("下一页")))
				}
				rendered := all.String()
				for _, id := range ids {
					if strings.Count(rendered, "<#"+id+">") != 1 {
						t.Fatal("missing or duplicate target", id)
					}
				}
				return page
			}
			last := checkPages(h.call(owner, click(r.button("下一页"))), false)
			r = h.call(owner, click(last.button("返回详情")))
			preview := h.call(owner, click(r.button("撤回广播消息")))
			last = checkPages(preview, true)
			confirm := click(last.button("确认撤回并暂停"))
			if last.button("确认撤回并暂停") != preview.button("确认撤回并暂停") {
				t.Fatal("changed confirmation")
			}
			if next, err := h.app.jobs.bc.Next(t.Context()); err != nil || next.IsZero() {
				t.Fatal("paging paused job", err)
			}
			deleted := make(map[string]bool)
			h.onRequest = func(req request) (int, string) {
				parts := strings.Split(req.path, "/")
				ch := parts[2]
				if req.method == "GET" && len(parts) == 3 {
					return 200, fmt.Sprintf(`{"id":"%s","type":0,"guild_id":"10"}`, ch)
				}
				msg := parts[4]
				if req.method == "GET" {
					return 200, fmt.Sprintf(`{"id":"%s","channel_id":"%s","author":{"id":"99","bot":true}}`, msg, ch)
				}
				if next, err := h.app.jobs.bc.Next(t.Context()); err != nil || !next.IsZero() {
					t.Fatal("delete before pause", err)
				}
				if req.method != "DELETE" || deleted[ch] {
					t.Fatal("unexpected deletion", req)
				}
				deleted[ch] = true
				return 204, ""
			}
			result := h.call(owner, confirm)
			expect(t, result, fmt.Sprintf("已撤回 %d 条，未确认 0 条", n))
			expect(t, result, "已暂停")
			if len(deleted) != n {
				t.Fatal("not all recalled", len(deleted))
			}
			expect(t, h.call(owner, confirm), expired)
			expect(t, h.call(owner, click(preview.button("下一页"))), expired)
			expect(t, h.call(owner, click(result.button("撤回广播消息"))), "没有可撤回")
			if work, err := h.app.jobs.bc.Claim(t.Context(), h.at.Add(time.Minute)); err != nil || work != nil {
				t.Fatal("ran after recall", err)
			}
		})
	}
}

func TestEndedBroadcastFullContent(t *testing.T) {
	h, _ := workflowsFixture(t)
	h.at = time.Date(2027, 1, 1, 15, 59, 0, 0, time.UTC)
	body := strings.Repeat("正文", 600) + "\n最后一行"
	h.openBroadcast(owner)
	h.call(owner, form(h.form.CustomID, channelInput("101"), input("body", body), input("when", "2027-01-02 00:00")))
	h.at = h.at.Add(time.Minute)
	work, err := h.app.jobs.bc.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal(err)
	}
	if err = work(t.Context()); err != nil {
		t.Fatal(err)
	}
	end := h.call(owner, subCommand("定时广播", "状态", str("编号", "1")))
	expect(t, end, "已结束")
	r := h.call(owner, click(end.button("查看完整内容")))
	expect(t, r, body)
	target := h.call(owner, click(r.button("下一页")))
	expect(t, target, "<#101>")
	expect(t, h.call(owner, click(target.button("上一页"))), body)
	back := h.call(owner, click(target.button("返回详情")))
	if back.button("编辑") != "" || back.button("恢复") != "" {
		t.Fatal("ended job became editable")
	}
	expect(t, back, "已结束")
}

func TestPartialRecallStaysPaused(t *testing.T) {
	h, _ := workflowsFixture(t)
	h.openBroadcast(owner)
	r := h.call(owner, form(h.form.CustomID, input("targets", "100,101"), input("body", "部分撤回"), input("when", "1")))
	r = h.call(owner, click(r.button("撤回广播消息")))
	h.onRequest = func(req request) (int, string) {
		switch req.method + " " + req.path {
		case "GET /channels/100":
			return 200, `{"id":"100","type":0,"guild_id":"10"}`
		case "GET /channels/100/messages/9001":
			return 200, `{"id":"9001","channel_id":"100","author":{"id":"99","bot":true}}`
		case "DELETE /channels/100/messages/9001":
			return 204, ""
		case "GET /channels/101":
			return 403, `{"code":50001,"message":"missing access"}`
		}
		t.Fatal("unexpected call", req)
		return 500, ""
	}
	r = h.call(owner, click(r.button("确认撤回并暂停")))
	expect(t, r, "已撤回 1 条，未确认 1 条")
	expect(t, r, "已暂停")
	r = h.call(owner, click(r.button("撤回广播消息")))
	expect(t, r, "<#101>")
	if strings.Contains(r.Content, "<#100>") || r.button("确认撤回消息") == "" {
		t.Fatal("wrong remaining messages", r)
	}
}
