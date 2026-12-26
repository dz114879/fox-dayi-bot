package fox

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/wiki"
	"github.com/disgoorg/snowflake/v2"
)

func TestWikiButtons(t *testing.T) {
	h := setup(t)
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Query().Get("includeWorks") != "1" {
			t.Error("missing works")
		}
		var items []string
		for i := range 6 {
			items = append(items, fmt.Sprintf(`{"title":"第%d项","url":"/faq/recent#%d","snippet":"%s"}`, i, i, strings.Repeat("字", 350)))
		}
		fmt.Fprintf(w, `{"results":[%s]}`, strings.Join(items, ","))
	}))
	defer server.Close()
	h.app.wiki = wiki.New(config.Wiki{BaseURL: server.URL, Limit: 6})
	cmd := slash("问题搜索", str("关键词", "示例"), object{"name": "包含作品", "type": 5, "value": true})
	expect(t, h.call(member, slash("问题搜索", str("关键词", "   "))), "关键词")
	first := h.call(role, cmd)
	expect(t, first, "1 / 2")
	expect(t, h.call(role, cmd), "10 秒")
	next := click(first.button("下一页"))
	share := click(first.button("公开本页"))
	expect(t, h.call(trusted, next), "只有发起人")
	expect(t, h.call(actorInfo{"3", "10", "101", []string{"50"}}, next), "只有发起人")
	expect(t, h.call(member, share), denied)
	second := h.call(member, next)
	expect(t, second, "2 / 2")
	if second.button("公开本页") != "" {
		t.Fatal("retained permission")
	}
	previous := h.call(role, click(second.button("上一页")))
	expect(t, previous, "1 / 2")
	h.onRequest = func(r request) (int, string) {
		if r.path != "/channels/100/messages" || r.method != "POST" || !strings.Contains(r.body, `"parse":[]`) || !strings.Contains(r.body, "第0项") || strings.Contains(r.body, "第5项") {
			t.Fatal(r)
		}
		return 200, `{"id":"880","channel_id":"100"}`
	}
	expect(t, h.call(role, share), "已发送到当前频道")
	expect(t, h.call(role, click(first.button("关闭"))), "已关闭")
	expect(t, h.call(role, next), expired)
	h.at = h.at.Add(10 * time.Second)
	normal := h.call(member, cmd)
	if normal.button("公开本页") != "" {
		t.Fatal("member share")
	}
	h.at = h.at.Add(200 * time.Millisecond)
	expect(t, h.call(member, cmd), "30 秒")
	if calls.Load() != 2 {
		t.Fatal(calls.Load())
	}
	h.at = h.at.Add(30 * time.Second)
	expect(t, h.call(member, cmd), "1 / 2")
	expect(t, h.call(owner, cmd), "1 / 2")
	expect(t, h.call(owner, cmd), "1 / 2")
	h.at = h.at.Add(10 * time.Minute)
	expect(t, h.call(member, click(normal.button("下一页"))), expired)
	if calls.Load() != 5 {
		t.Fatal(calls.Load())
	}
}

func TestBoundedStateAndRestart(t *testing.T) {
	now := time.Now()
	who := caller{identity{10, 100, 2}, config.Trusted}
	var p panels
	var saved string
	for range maxPanels {
		saved = p.add(who, panel{kind: wikiPanel, pages: []string{"text"}}, now)
		if saved == "" {
			t.Fatal("capacity")
		}
	}
	if p.add(who, panel{}, now) != "" {
		t.Fatal("panels unbounded")
	}
	var fresh panels
	if _, err := fresh.resolve(who, buttonID(saved, "page", 0), now); err != expired {
		t.Fatal(err)
	}
	if p.add(who, panel{}, now.Add(11*time.Minute)) == "" || len(p.entries) != 1 {
		t.Fatal("expiry")
	}
	var c cooldowns
	for i := range 4096 {
		if err := c.take(1+snowflake.ID(i), now, time.Second); err != "" {
			t.Fatal(err)
		}
	}
	if c.take(5000, now, time.Second) != busy || c.take(5000, now.Add(time.Second), time.Second) != "" || len(c.until) != 1 {
		t.Fatal("cooldowns")
	}
}
