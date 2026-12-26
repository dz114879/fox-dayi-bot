// Package wiki queries the community search API and prepares Discord-sized pages.
package wiki

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"fox-dayi-bot/internal/config"
	"fox-dayi-bot/internal/view"
)

const (
	Timeout = 15 * time.Second
	maxBody = 1 << 20
)

var (
	ErrEmpty       = errors.New("请先输入搜索关键词")
	ErrUnavailable = errors.New("Wiki 搜索服务异常，请稍后再试")
	ErrTimeout     = errors.New("Wiki 搜索超时，请稍后再试")
)

type Client struct {
	settings config.Wiki
	http     *http.Client
}

func New(settings config.Wiki) *Client {
	return &Client{settings, &http.Client{Timeout: Timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// Search returns zero pages for a successful empty search. Upstream errors
// and invalid payloads are different from an empty result.
func (c *Client) Search(ctx context.Context, q string, works bool) ([]string, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, ErrEmpty
	}
	base := c.settings.BaseURL
	params := url.Values{"q": {q}, "limit": {fmt.Sprint(c.settings.Limit)}}
	if works {
		params.Set("includeWorks", "1")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/search?"+params.Encode(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, requestError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, requestError(err)
	}
	var doc struct {
		Results []result `json:"results"`
	}
	if len(data) > maxBody || json.Unmarshal(data, &doc) != nil || doc.Results == nil {
		return nil, ErrUnavailable
	}
	return render(base, doc.Results[:min(c.settings.Limit, len(doc.Results))])
}

func requestError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrTimeout
	}
	return ErrUnavailable
}

var sectionNames = map[string]string{
	"faq": "常见问题", "recent": "近期常见", "discord": "Discord", "st-usage": "酒馆使用",
	"st-basics": "酒馆基础", "install": "安装", "troubleshooting": "报错对照表", "tools": "工具",
	"works": "作品", "credits": "致谢", "general": "通用", "claude": "Claude", "deepseek": "DeepSeek",
	"gemini-api": "Gemini API", "gemini-build": "Gemini Build", "gemini-cli": "Gemini CLI",
}

func category(path, title string) (string, int) {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if strings.Contains(title, "近期常见") || parts[0] == "faq" && len(parts) > 1 && parts[1] == "recent" {
		return "常见问题 · 近期常见", 0
	}
	if parts[0] == "" {
		return "首页", 2
	}
	rank := 2
	if parts[0] == "faq" {
		rank = 1
	}
	parts = parts[:min(len(parts), 2)]
	for i, p := range parts {
		if label, ok := sectionNames[p]; ok {
			parts[i] = label
		}
	}
	return view.Text(strings.Join(parts, " · "), 90), rank
}

func render(base string, items []result) ([]string, error) {
	root, err := url.Parse(base + "/")
	if err != nil {
		return nil, ErrUnavailable
	}
	type group struct {
		rank   int
		label  string
		blocks []view.Block
	}
	var groups []*group
	byLabel := make(map[string]*group)
	for _, item := range items {
		title := view.Text(item.Title, 120)
		if title == "" || strings.TrimSpace(item.URL) == "" {
			continue
		}
		u, err := root.Parse(item.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
			continue
		}
		link := strings.NewReplacer(")", "%29", "(", "%28", "<", "%3C", ">", "%3E", "\\", "%5C").Replace(u.String())
		if view.Units(link) > 900 {
			continue
		}
		label, rank := category(u.Path, title)
		g := byLabel[label]
		if g == nil {
			g = &group{rank: rank, label: label}
			byLabel[label] = g
			groups = append(groups, g)
		}
		text := "[" + title + "](<" + link + ">)"
		snippet := view.Text(strings.NewReplacer("\\r", " ", "\\n", " ").Replace(item.Snippet), 360)
		if snippet != "" {
			text += "\n" + snippet
		}
		text += "\n来源 · " + view.Text(u.Hostname(), 120)
		g.blocks = append(g.blocks, view.Block{Section: g.label, Body: text})
	}
	if len(items) > 0 && len(groups) == 0 {
		return nil, ErrUnavailable
	}
	slices.SortStableFunc(groups, func(a, b *group) int { return a.rank - b.rank })
	var blocks []view.Block
	for _, g := range groups {
		blocks = append(blocks, g.blocks...)
	}
	return view.Pages(blocks), nil
}
