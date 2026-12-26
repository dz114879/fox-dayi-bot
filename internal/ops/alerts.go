// Package ops emits only predefined events and numeric identifiers.
// It never forwards errors, request URLs, environment contents or user input.
package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Code uint8

const (
	Internal Code = iota
	Started
	Stopped
	Offline
	Restored
	Unlisted
	Missing
	Registration
	Residency
	Startup
	Database
	OCR
	Broadcast
	Moderation
	Interaction
	PendingRole
	PendingDelivery
	PendingVote
	Recovery
	Scheduler
	Permission
)

var names = []string{"程序错误", "服务启动", "正常关闭", "Gateway 长时间断线", "Gateway 恢复", "发现未授权服务器", "尚未加入配置中的服务器", "命令同步失败", "驻留核对失败", "启动或运行失败", "数据库异常", "图片识别异常", "定时广播异常", "预约或处罚待核对", "交互回执失败", "身份组变更待核实 · 处罚记录", "通知或留证待核对 · 处罚记录", "投票删帖待核对 · 处罚记录", "任务恢复异常", "定时任务执行中断", "服务器权限检查异常"}

// WorkflowEvent maps internal causes to a fixed, privacy-safe vocabulary.
func WorkflowEvent(kind string) Code {
	switch {
	case strings.HasPrefix(kind, "broadcast-"):
		return Broadcast
	case kind == "role_unknown" || kind == "role_writeback" || kind == "recovered_executing" || kind == "recovered_reversing":
		return PendingRole
	case strings.HasPrefix(kind, "delete_"):
		return PendingVote
	case strings.HasPrefix(kind, "delivery_") || strings.HasPrefix(kind, "log_") || kind == "template_failed":
		return PendingDelivery
	case strings.HasPrefix(kind, "recovery_"):
		return Recovery
	case kind == "task_interrupted":
		return Scheduler
	default:
		return Moderation
	}
}

func (c Code) String() string {
	if int(c) >= len(names) {
		return names[0]
	}
	return names[c]
}

type Event struct {
	Code Code
	ID   uint64
}
type notice struct {
	Event
	Count int
}
type Sender func(context.Context, string) bool

var webhook = regexp.MustCompile(`^/api(?:/v[0-9]+)?/webhooks/[1-9][0-9]*/[a-zA-Z0-9_.-]+$`)

func Webhook(raw string, transport http.RoundTripper) Sender {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host != "discord.com" || !webhook.MatchString(u.Path) || u.RawPath != "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		slog.Warn("运维 Webhook 配置无效，使用本地日志")
		return nil
	}
	client := &http.Client{Transport: transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return func(ctx context.Context, text string) bool {
		data, err := json.Marshal(map[string]any{"content": text, "allowed_mentions": map[string]any{"parse": []string{}}})
		if err != nil {
			return false
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(data))
		if err != nil {
			return false
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode >= 200 && res.StatusCode < 300
	}
}

type bucket struct {
	until      time.Time
	duplicates int
}
type Hub struct {
	mu      sync.Mutex
	groups  map[Event]bucket
	queue   chan notice
	cancel  context.CancelFunc
	done    chan struct{}
	closed  bool
	dropped atomic.Int64
	now     func() time.Time
}

func New(send Sender) *Hub {
	h := &Hub{groups: make(map[Event]bucket), done: make(chan struct{}), now: time.Now}
	if send == nil {
		close(h.done)
		return h
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	h.queue = make(chan notice, 32)
	go func() {
		defer close(h.done)
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				h.mu.Lock()
				if !h.closed {
					h.flush(h.now(), false)
				}
				h.mu.Unlock()
			case n, ok := <-h.queue:
				if !ok || ctx.Err() != nil {
					return
				}
				text := "Fox · " + n.Code.String()
				if n.ID != 0 {
					text += fmt.Sprintf(" · ID %d", n.ID)
				}
				if n.Count > 1 {
					text += fmt.Sprintf(" · 同类事件 %d 次", n.Count)
				}
				if !send(ctx, text) {
					slog.Warn("运维告警投递失败", "event", n.Code.String())
				}
			}
		}
	}()
	return h
}
func (h *Hub) push(n notice) {
	if n.Code == Started || n.Code == Stopped || n.Code == Restored {
		slog.Info(n.Code.String(), "id", n.ID, "count", n.Count)
	} else {
		slog.Warn(n.Code.String(), "id", n.ID, "count", n.Count)
	}
	if h.queue == nil {
		return
	}
	select {
	case h.queue <- n:
	default:
		if h.dropped.Add(1) == 1 {
			slog.Warn("运维队列已满，超出部分写入本地日志")
		}
	}
}
func (h *Hub) flush(now time.Time, all bool) {
	for k, v := range h.groups {
		if !all && v.until.After(now) {
			continue
		}
		delete(h.groups, k)
		if v.duplicates > 0 {
			h.push(notice{k, v.duplicates})
		}
	}
}
func (h *Hub) Emit(code Code, id uint64) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return
	}
	now := h.now()
	h.flush(now, false)
	key := Event{code, id}
	if code != Started && code != Stopped && code != Restored && code != Offline {
		if prev, ok := h.groups[key]; ok {
			prev.duplicates++
			h.groups[key] = prev
			return
		}
		if len(h.groups) < 128 {
			h.groups[key] = bucket{until: now.Add(time.Minute)}
		}
	}
	h.push(notice{key, 1})
}
func (h *Hub) Close(ctx context.Context) {
	if h == nil {
		return
	}
	h.mu.Lock()
	if !h.closed {
		h.flush(h.now(), true)
		h.closed = true
		if h.queue != nil {
			close(h.queue)
		}
	}
	h.mu.Unlock()
	select {
	case <-h.done:
	case <-ctx.Done():
	}
	if h.cancel != nil {
		h.cancel()
	}
}

type Link struct {
	down       time.Time
	sent       bool
	Reconnects atomic.Int64
}

func (l *Link) Sample(h *Hub, at time.Time, ready bool) {
	if ready {
		if !l.down.IsZero() {
			l.Reconnects.Add(1)
		}
		if l.sent {
			h.Emit(Restored, 0)
		}
		l.down = time.Time{}
		l.sent = false
		return
	}
	if l.down.IsZero() {
		l.down = at
	}
	if !l.sent && at.Sub(l.down) >= 2*time.Minute {
		l.sent = true
		h.Emit(Offline, 0)
	}
}
