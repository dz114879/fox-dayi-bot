package ops

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCoalescingAndLink(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	h := New(func(_ context.Context, s string) bool { mu.Lock(); sent = append(sent, s); mu.Unlock(); return true })
	var l Link
	start := time.Unix(1200, 0)
	l.Sample(h, start, false)
	l.Sample(h, start.Add(time.Minute), true)
	l.Sample(h, start.Add(2*time.Minute), false)
	l.Sample(h, start.Add(4*time.Minute), false)
	l.Sample(h, start.Add(5*time.Minute), false)
	l.Sample(h, start.Add(6*time.Minute), true)
	for range 8 {
		h.Emit(OCR, 55)
	}
	h.Close(t.Context())
	h.Emit(OCR, 55)
	mu.Lock()
	defer mu.Unlock()
	if l.Reconnects.Load() != 2 || len(sent) != 4 || !strings.Contains(sent[0], "断线") || !strings.Contains(sent[1], "恢复") || !strings.Contains(sent[3], "7 次") {
		t.Fatal(sent)
	}
}
func TestBackpressure(t *testing.T) {
	entered := make(chan struct{})
	h := New(func(ctx context.Context, _ string) bool {
		select {
		case <-entered:
		default:
			close(entered)
		}
		<-ctx.Done()
		return false
	})
	h.Emit(Started, 0)
	<-entered
	for i := range 250 {
		h.Emit(Missing, uint64(i))
	}
	if h.dropped.Load() == 0 || len(h.queue) > 32 || len(h.groups) > 128 {
		t.Fatal("unbounded")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	h.Close(ctx)
	select {
	case <-h.done:
	case <-time.After(time.Second):
		t.Fatal("worker leaked")
	}
}

type transport func(*http.Request) (*http.Response, error)

func (t transport) RoundTrip(r *http.Request) (*http.Response, error) { return t(r) }
func TestWebhookRedaction(t *testing.T) {
	var b bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewJSONHandler(&b, nil)))
	secret := rand.Text()
	for _, s := range []string{"", "https://local.invalid/" + secret, "https://discord.com/api/webhooks/10/" + secret + "?test=1"} {
		if Webhook(s, nil) != nil {
			t.Fatal("unsafe URL")
		}
	}
	var calls int
	send := Webhook("https://discord.com/api/webhooks/10/"+secret, transport(func(r *http.Request) (*http.Response, error) {
		calls++
		data, _ := io.ReadAll(r.Body)
		if bytes.Contains(data, []byte(secret)) || !bytes.Contains(data, []byte("allowed_mentions")) {
			t.Error("unsafe content")
		}
		return nil, errors.New("network " + secret)
	}))
	h := New(send)
	h.Emit(Database, 7)
	h.Close(t.Context())
	if calls != 1 || strings.Contains(b.String(), secret) {
		t.Fatal("secret or recursive alert")
	}
}
