package fox

import (
	"context"
	"net/http/httptrace"
	"testing"
	"testing/synctest"
	"time"
)

func TestPublicPing(t *testing.T) {
	h := setup(t)
	h.at = h.at.Add(3*24*time.Hour + 11*time.Hour + 16*time.Minute)
	for _, who := range []actorInfo{owner, trusted, role} {
		r := h.call(who, slash("ping"))
		if r.Flags != 0 || len(r.Embeds)+len(r.Components) != 0 || r.Content != "**Pong!**　延迟 `42 ms` · 已运行 `3天 12小时 16分钟` · `v2.1.0`" {
			t.Fatal(r)
		}
	}
	h.app.status = func() (string, time.Duration) { return "private", 0 }
	expect(t, h.call(owner, slash("ping")), "未知")
	expect(t, h.call(owner, click("fox:old:status:1")), expired)
	jobs := h.call(trusted, subCommand("定时广播", "面板"))
	expect(t, h.call(trusted, click(jobs.button("刷新"))), "本服广播 · 第 1 页")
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
