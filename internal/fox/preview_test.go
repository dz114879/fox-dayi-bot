package fox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/sim"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func TestPrivateDraftNeverQueued(t *testing.T) {
	h := setup(t)
	h.app.PreviewDrafts = true
	h.onRequest = func(r request) (int, string) {
		if r.method == "GET" && r.path == "/channels/101" {
			return 200, `{"id":"101","type":0,"guild_id":"10"}`
		}
		t.Fatalf("unexpected %s %s", r.method, r.path)
		return 0, ""
	}
	h.openBroadcast(owner)
	if strings.Contains(h.formJSON, `"disabled"`) || !strings.Contains(h.formJSON, `"custom_id":"channels"`) {
		t.Fatal(h.formJSON)
	}
	var doc struct {
		Components []json.RawMessage `json:"components"`
	}
	if json.Unmarshal([]byte(h.formJSON), &doc) != nil || len(doc.Components) != 5 {
		t.Fatal("invalid modal")
	}
	selected := object{"type": 8, "custom_id": "channels", "values": []string{"101"}}
	x := form(h.form.CustomID, selected, input("body", "1111"), input("when", "1"))
	result := h.call(owner, x)
	expect(t, result, "已保存为私密草稿")
	if strings.Contains(result.Content, "-demo") {
		t.Fatal("unexpected demo hint")
	}
	cmd := subCommand("定时广播", "面板", str("搜索", "1111"))
	expect(t, h.call(trusted, cmd), "暂无匹配")
	r := h.call(owner, cmd)
	expect(t, r, "1111")
	r = h.call(owner, click(r.button("草稿 D1")))
	expect(t, r, "1111")
	n := 0
	if err := h.app.store.DB().QueryRow("select count(*) from broadcasts").Scan(&n); err != nil || n != 0 {
		t.Fatal(err, n)
	}
	expect(t, h.call(owner, click(r.button("确认删除草稿"))), "已删除私密草稿")
	expect(t, h.call(owner, cmd), "暂无匹配")
}

func TestOnlyFutureBroadcastsScheduled(t *testing.T) {
	h := setup(t)
	h.app.PreviewDrafts = true
	d := sim.New()
	d.Channels[101] = community.Channel{ID: 101, Guild: 10}
	d.Members[sim.Pair{Guild: 10, User: 1}] = community.Member{Present: true}
	h.app.jobs = preview(h.app.store.DB(), h.app.cfg, d)
	save := func(body string) wire {
		h.openBroadcast(owner)
		return h.call(owner, form(h.form.CustomID, channelInput("101"), input("when", "1"), input("body", body)))
	}
	expect(t, save("1111"), "私密草稿 D1")
	expect(t, save("呃啊"), "私密草稿 D2")
	enable := func() {
		rt, err := h.app.attach(t.Context(), d, config.Workflows{Broadcast: true}, nil, true)
		if err != nil || rt.Broadcast == nil || rt.Moderation != nil {
			t.Fatal(err)
		}
	}
	enable()
	if due, err := h.app.jobs.bc.Next(t.Context()); err != nil || !due.IsZero() || len(d.Sent) != 0 {
		t.Fatal("old drafts entered queue", err)
	}
	r := h.call(owner, subCommand("定时广播", "面板", str("搜索", "呃啊")))
	expect(t, r, "草稿")
	expect(t, r, "D2")
	r = save("新的任务")
	expect(t, r, "投递成功 1")
	active := r.button("暂停")
	h.at = h.at.Add(30 * time.Second)
	enable()
	expect(t, h.call(owner, subCommand("定时广播", "面板", str("搜索", "新的任务"))), "运行中")
	var traced string
	h.app.jobs.bc.OnRun = func(job int64, kind, status string) { traced = fmt.Sprint(job, " ", kind, " ", status) }
	h.at = h.at.Add(30 * time.Second)
	work, err := h.app.jobs.bc.Claim(t.Context(), h.at)
	if err != nil || work == nil {
		t.Fatal("missing scheduled task", err)
	}
	if err = work(t.Context()); err != nil || len(d.Sent) != 2 || traced != "1 scheduled done" {
		t.Fatal(err, len(d.Sent), traced)
	}
	for _, sent := range d.Sent {
		if sent.Channel != 101 || !strings.Contains(sent.Text, "新的任务") {
			t.Fatal("unexpected delivery")
		}
	}
	expect(t, h.call(owner, click(active)), "已暂停")
	h.at = h.at.Add(5 * time.Minute)
	if work, err = h.app.jobs.bc.Claim(t.Context(), h.at); err != nil || work != nil {
		t.Fatal("task after pause", err)
	}
	r = h.call(owner, subCommand("定时广播", "面板"))
	expect(t, r, "D1")
	expect(t, r, "D2")
	expect(t, r, "已暂停")
}

func TestReadBackUncertainDeferredResponse(t *testing.T) {
	h := setup(t)
	h.ack = discord.InteractionResponseTypeDeferredCreateMessage
	raw := []byte(`{"type":2,"id":"900","application_id":"99","version":1,"token":"sample","guild_id":"10","channel":{"id":"100","type":0,"guild_id":"10"},"member":{"user":{"id":"1"},"roles":[]},"data":{"id":"123","type":1,"name":"ping"}}`)
	interaction, err := discord.UnmarshalInteraction(raw)
	if err != nil {
		t.Fatal(err)
	}
	e := &events.InteractionCreate{Interaction: interaction}
	flags := "192"
	h.onRequest = func(r request) (int, string) {
		if r.method != "GET" || r.path != "/webhooks/99/sample/messages/@original" {
			t.Fatal(r.path)
		}
		return 200, `{"id":"90","channel_id":"100","author":{"id":"99"},"flags":` + flags + `}`
	}
	if !h.app.confirmDeferred(t.Context(), e, context.DeadlineExceeded) {
		t.Fatal("missed accepted callback")
	}
	flags = "64"
	if h.app.confirmDeferred(t.Context(), e, context.DeadlineExceeded) {
		t.Fatal("accepted complete response")
	}
	if h.app.confirmDeferred(t.Context(), e, &rest.Error{Code: 10062}) {
		t.Fatal("retried expired response")
	}
	if len(h.calls) != 2 {
		t.Fatal(len(h.calls))
	}
}
