package fox

import (
	"context"
	"net/http/httptrace"
	"testing"
	"testing/synctest"
	"time"

	"github.com/disgoorg/disgo/discord"
)

func TestRefreshKeepsCurrentPanel(t *testing.T) {
	h := setup(t)
	page := h.call(owner, slash("ping"))
	for i, label := range []string{"概览", "系统环境", "运行时", "业务统计"} {
		if i > 0 {
			page = h.call(owner, click(page.button(label)))
		}
		page = h.call(owner, click(page.button("刷新")))
		if h.ack != discord.InteractionResponseTypeUpdateMessage {
			t.Fatal("refresh must include the full updated page in its initial response")
		}
		if len(page.Components) != 2 || !page.Components[0].Buttons[i].Disabled || page.button("刷新") == "" {
			t.Fatalf("lost active tab %q after refresh", label)
		}
	}
	jobs := h.call(trusted, subCommand("定时广播", "面板"))
	expect(t, h.call(trusted, click(jobs.button("刷新"))), "本服广播 · 第 1 页")
}

func TestStatusViewsArePrivate(t *testing.T) {
	h := setup(t)
	expect(t, h.call(role, slash("ping")), denied)
	r := h.call(owner, slash("ping"))
	expect(t, r, "进程 RSS")
	stats := click(r.button("业务统计"))
	expect(t, h.call(trusted, stats), "只有发起人")
	page := h.call(owner, stats)
	if h.ack != discord.InteractionResponseTypeUpdateMessage {
		t.Fatal("status tab used deferred update")
	}
	expect(t, page, "API 名单 · 0")
	expect(t, page, "无计划任务")
	h.call(trusted, addRule("example.net"))
	page = h.call(owner, click(page.button("刷新")))
	expect(t, page, "API 名单 · 1")
	page = h.call(owner, click(page.button("运行时")))
	expect(t, page, "Go 堆")
	expect(t, page, "峰值 RSS")
	page = h.call(owner, click(page.button("系统环境")))
	expect(t, page, "cgroup 限额")
	h.app.cfg.Owner = 2
	expect(t, h.call(owner, click(page.button("刷新"))), denied)
	h.at = h.at.Add(11 * time.Minute)
	h.app.cfg.Owner = 1
	expect(t, h.call(owner, stats), expired)
}

func TestCallbackWriteAndResponseDeadlines(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		writes := 0
		parent := httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
			WroteRequest: func(httptrace.WroteRequestInfo) { writes++ },
		})
		sent, stop := callbackContext(parent)
		defer stop()
		stalled, cancel := callbackContext(parent)
		defer cancel()
		time.Sleep(100 * time.Millisecond)
		httptrace.ContextClientTrace(sent).WroteRequest(httptrace.WroteRequestInfo{})
		httptrace.ContextClientTrace(stalled).WroteRequest(httptrace.WroteRequestInfo{Err: context.Canceled})
		time.Sleep(2650 * time.Millisecond)
		synctest.Wait()
		if sent.Err() != nil || stalled.Err() == nil || writes != 2 {
			t.Fatal("incorrect write deadline or lost diagnostics", sent.Err(), stalled.Err(), writes)
		}
		time.Sleep(2300 * time.Millisecond)
		synctest.Wait()
		if sent.Err() != context.DeadlineExceeded {
			t.Fatal("missing response deadline")
		}
	})
}
