package fox

import (
	"crypto/rand"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
)

type identity struct {
	guild, channel, user snowflake.ID
}

type caller struct {
	identity
	tier config.Tier
}

type cooldowns struct {
	mu    sync.Mutex
	until map[snowflake.ID]time.Time
}

// Never evict an active cooldown. Sweep expired users on capacity pressure.
func (c *cooldowns) take(id snowflake.ID, now time.Time, period time.Duration) string {
	if period == 0 {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.until == nil {
		c.until = make(map[snowflake.ID]time.Time)
	}
	if wait := c.until[id].Sub(now); wait > 0 {
		return fmt.Sprintf("冷却中，%d 秒后可再试。", (wait+time.Second-1)/time.Second)
	}
	const maxKeys = 4096
	if len(c.until) >= maxKeys {
		for k, end := range c.until {
			if !now.Before(end) {
				delete(c.until, k)
			}
		}
		if len(c.until) >= maxKeys {
			return busy
		}
	}
	c.until[id] = now.Add(period)
	return ""
}

type panelKind uint8

const (
	wikiPanel panelKind = iota
	reportPanel
	searchPanel
	deletePanel
	importPanel
	historyPanel
	formPanel
	confirmPanel
	broadcastPanel
	detailsPanel
	casesPanel
	recordPanel
	settingsPanel
	linkedPanel
)

const (
	busy    = "当前请求较多，请稍后再试。"
	expired = "页面已过期或已关闭，请重新打开。"
	denied  = "当前身份没有这项操作权限。"
)

// Panels hold immutable display data. Authorization is checked with the fresh
// interaction for every button, including confirmation and public sharing.
type panel struct {
	ownerOnly bool
	draft     *draft
	owner     identity
	expires   time.Time
	kind      panelKind
	pages     []string
	query     string
	entry     catalog.Entry
	batch     *catalog.Plan
	decisions []byte
	title     string
	cancel    int64
}

type panels struct {
	mu      sync.Mutex
	entries map[string]panel
}

const maxPanels = 128

func (p *panels) add(who caller, s panel, now time.Time) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries == nil {
		p.entries = make(map[string]panel)
	}
	batches := 0
	for k, v := range p.entries {
		if !now.Before(v.expires) {
			delete(p.entries, k)
		} else if v.batch != nil {
			batches++
		}
	}
	if len(p.entries) >= maxPanels || s.batch != nil && batches >= 3 {
		return ""
	}
	id := rand.Text()
	s.owner = who.identity
	s.expires = now.Add(10 * time.Minute)
	p.entries[id] = s
	return id
}

type action struct {
	id, operation string
	page          int
	panel         panel
}

func (p *panels) resolve(who caller, customID string, now time.Time) (action, string) {
	parts := strings.Split(customID, ":")
	if len(parts) != 4 || parts[0] != "fox" {
		return action{}, expired
	}
	index, err := strconv.Atoi(parts[3])
	if err != nil || index < 0 || index > 1000000 {
		return action{}, expired
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.entries[parts[1]]
	if !ok || !now.Before(s.expires) {
		delete(p.entries, parts[1])
		return action{}, expired
	}
	if s.owner != who.identity {
		return action{}, "只有发起人可以操作这个面板。"
	}
	if (s.kind != wikiPanel || parts[2] == "share") && who.tier < config.Trusted {
		return action{}, denied
	}
	if (s.kind == importPanel || s.ownerOnly) && who.tier != config.Owner {
		return action{}, denied
	}
	a := action{parts[1], parts[2], index, s}
	if a.operation == "close" {
		return a, ""
	}
	// Check each action against its own panel before reading any payload.
	var valid bool
	switch s.kind {
	case wikiPanel:
		valid = (a.operation == "page" || a.operation == "share") && index < len(s.pages)
	case reportPanel, historyPanel:
		valid = a.operation == "page" && index < len(s.pages)
	case searchPanel:
		valid = a.operation == "page"
	case deletePanel:
		valid = a.operation == "delete"
	case importPanel:
		if s.batch == nil || len(s.decisions) != len(s.batch.Conflicts) {
			return action{}, expired
		}
		switch a.operation {
		case "import":
			valid = true
		case "keepAll", "replaceAll", "manual", "pickOld", "pickNew", "review":
			valid = s.batch.CanResolve() && index < len(s.decisions)
		}
	case formPanel:
		valid = a.operation == "submit" && s.draft != nil
	case confirmPanel:
		valid = s.draft != nil && (a.operation == "confirm" ||
			a.operation == "view" && len(s.pages) > 1 && index < len(s.pages) &&
				(s.draft.kind == "recallJob" || s.draft.kind == "punish" || s.draft.kind == "revoke" || s.draft.kind == "cancelAll"))
	case linkedPanel:
		valid = s.draft != nil && s.draft.linked && a.operation == "linkForm" && index == 0
	case settingsPanel:
		valid = s.draft != nil && s.draft.settings != nil && a.operation == "cfg" && index < len(s.draft.settings.buttons)
	case casesPanel:
		valid = s.draft != nil && (a.operation == "reload" || (a.operation == "history" && index <= s.draft.last) || (a.operation == "filter" && index < len(s.draft.filters)) || (a.operation == "record" && index < len(s.draft.selections)))
	case recordPanel:
		valid = s.draft != nil && (a.operation == "detailPage" && len(s.pages) > 1 && index < len(s.pages) ||
			a.operation == "returnList" && s.draft.kind != "" ||
			a.operation == "cancelOne" && s.cancel != 0 && index == 0)
	case broadcastPanel:
		if s.draft == nil {
			return action{}, expired
		}
		switch a.operation {
		case "refresh":
			a.operation = "jobs"
			valid = true
		case "jobs", "new":
			valid = true
		case "draft":
			valid = index < len(s.draft.previews)
		case "open":
			valid = index < len(s.draft.jobList)
		}
	case detailsPanel:
		switch a.operation {
		case "view":
			valid = s.draft != nil && index < len(s.pages)
		case "pause", "resume", "recallJob", "edit", "cancelJob", "deleteJob", "sendNow", "back":
			valid = s.draft != nil
		}
	}
	if !valid {
		return action{}, expired
	}
	return a, ""
}

func (p *panels) consume(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.entries[id]
	delete(p.entries, id)
	return ok
}

type reply struct {
	embeds []discord.Embed
	text   string
	rows   []discord.LayoutComponent
	files  []*discord.File
}

func plain(s string) reply { return reply{text: s} }

func buttonID(id, op string, index int) string {
	return fmt.Sprintf("fox:%s:%s:%d", id, op, index)
}

func pageButtons(id, op string, index, total int) []discord.ActionRowSubComponent {
	return []discord.ActionRowSubComponent{
		discord.NewSecondaryButton("上一页", buttonID(id, op, max(0, index-1))).WithDisabled(index == 0),
		discord.NewSecondaryButton("下一页", buttonID(id, op, index+1)).WithDisabled(index+1 >= total),
	}
}

func pageReply(id string, s panel, index int, tier config.Tier) reply {
	buttons := pageButtons(id, "page", index, len(s.pages))
	title := "查成分 · 地址核查"
	if s.title != "" {
		title = s.title
	}
	if s.kind == wikiPanel {
		title = "Wiki 搜索结果"
		if tier >= config.Trusted {
			buttons = append(buttons, discord.NewPrimaryButton("公开本页", buttonID(id, "share", index)))
		}
	}
	buttons = append(buttons, discord.NewSecondaryButton("关闭", buttonID(id, "close", 0)))
	return reply{text: fmt.Sprintf("**%s**　%d / %d\n\n%s", title, index+1, len(s.pages), s.pages[index]), rows: []discord.LayoutComponent{discord.NewActionRow(buttons...)}}
}

func (a *App) showPages(who caller, kind panelKind, pages []string) reply {
	s := panel{kind: kind, pages: pages}
	if kind == reportPanel && len(pages) == 1 {
		return plain("**查成分 · 地址核查**\n\n" + pages[0])
	}
	id := a.panels.add(who, s, a.now())
	if id == "" {
		return plain(busy)
	}
	return pageReply(id, s, 0, who.tier)
}

func card(title, text string, rows ...discord.LayoutComponent) reply {
	return reply{embeds: []discord.Embed{{Title: title, Description: text}}, rows: rows}
}
