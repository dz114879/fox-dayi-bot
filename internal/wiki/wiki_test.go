package wiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/view"
)

func TestWikiProtocol(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Path != "/api/search" || q.Get("q") != "中文 & 示例" || q.Get("limit") != "5" {
			t.Error(r.Method, r.URL)
		}
		if (requests == 1 && q.Has("includeWorks")) || (requests == 2 && q.Get("includeWorks") != "1") {
			t.Error(q)
		}
		fmt.Fprint(w, `{"results":[{"title":"使用工具","url":"/tools/install","snippet":"安装方法"},{"title":"FAQ 详情","url":"/faq/discord"},{"title":"新问题","url":"/faq/recent#1"}]}`)
	}))
	defer srv.Close()
	client := New(config.Wiki{BaseURL: srv.URL, Limit: 5})
	if client.http.Timeout != 15*time.Second {
		t.Fatal("timeout")
	}
	if _, err := client.Search(t.Context(), " \n ", false); err != ErrEmpty {
		t.Fatal(err)
	}
	for _, works := range []bool{false, true} {
		pages, err := client.Search(t.Context(), " 中文 & 示例 ", works)
		if err != nil || len(pages) != 1 {
			t.Fatal(pages, err)
		}
		body := pages[0]
		a, b, c := strings.Index(body, "新问题"), strings.Index(body, "FAQ 详情"), strings.Index(body, "使用工具")
		if a < 0 || a > b || b > c || !strings.Contains(body, srv.URL+"/tools/install") || !strings.Contains(body, "来源") || !strings.Contains(body, "安装方法") {
			t.Fatal(body)
		}
	}
	if requests != 2 {
		t.Fatal(requests)
	}
}

func TestWikiFailureFeedback(t *testing.T) {
	for _, tc := range []struct {
		code int
		body string
		want error
	}{
		{200, `{"results":[]}`, nil}, {500, "", ErrUnavailable}, {200, "{}", ErrUnavailable}, {200, "[", ErrUnavailable},
		{200, `{"results":[{"title":"bad","url":"javascript:test"}]}`, ErrUnavailable},
		{200, strings.Repeat(" ", maxBody+1), ErrUnavailable},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(tc.code); fmt.Fprint(w, tc.body) }))
		c := New(config.Wiki{BaseURL: srv.URL, Limit: 5})
		pages, err := c.Search(t.Context(), "示例", false)
		srv.Close()
		if !errors.Is(err, tc.want) || len(pages) != 0 {
			t.Fatal(tc.code, len(tc.body), err)
		}
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := New(config.Wiki{BaseURL: "https://example.invalid", Limit: 5}).Search(ctx, "超时", false)
	if err != ErrTimeout {
		t.Fatal(err)
	}
}

func TestPages(t *testing.T) {
	var results []result
	for i := 0; i < 51; i++ {
		results = append(results, result{Title: fmt.Sprintf("文章-%02d [link] @everyone", i), URL: fmt.Sprintf("/tools/install/%d", i), Snippet: strings.Repeat("🦊", 240)})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer srv.Close()
	pages, err := New(config.Wiki{BaseURL: srv.URL, Limit: 50}).Search(t.Context(), "测试", false)
	if err != nil || len(pages) < 2 {
		t.Fatal(len(pages), err)
	}
	for _, p := range pages {
		if view.Units(p) > 1780 || !strings.HasPrefix(p, "**工具 · 安装**") || strings.Contains(p, "@everyone") {
			t.Fatal("bad page", p)
		}
	}
	text := strings.Join(pages, "\n")
	if strings.Contains(text, "文章-50") || strings.Count(text, "文章-") != 50 {
		t.Fatal("result limit")
	}
}
