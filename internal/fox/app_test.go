package fox

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"fox-dayi-bot/internal/catalog"
	"fox-dayi-bot/internal/config"
)

type request struct{ method, path, query, body string }
type wire struct {
	Flags      int             `json:"flags"`
	Embeds     []discord.Embed `json:"embeds"`
	Content    string          `json:"content"`
	Components []struct {
		Buttons []struct {
			Label    string `json:"label"`
			ID       string `json:"custom_id"`
			Disabled bool   `json:"disabled"`
		} `json:"components"`
	} `json:"components"`
}

func (r wire) button(label string) string {
	for _, row := range r.Components {
		for _, b := range row.Buttons {
			if b.Label == label && !b.Disabled {
				return b.ID
			}
		}
	}
	return ""
}

// exercise disgo's real interaction decoder and outgoing REST serializers using
// a transport that cannot reach the network.
type harness struct {
	modalFromCard bool
	votePanel     string
	seq           int
	form          discord.ModalCreate
	formJSON      string
	t             *testing.T
	app           *App
	at            time.Time
	ack           discord.InteractionResponseType
	failAck       bool
	result        wire
	files         map[string][]byte
	calls         []request
	onRequest     func(request) (int, string)
}

func setup(t *testing.T) *harness {
	t.Helper()
	h := &harness{t: t, at: time.Unix(1000, 0)}
	store, err := catalog.Open(t.Context(), filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	api := rest.New(rest.NewClient("", rest.WithURL("https://local.invalid"), rest.WithHTTPClient(&http.Client{Transport: h}),
		rest.WithLogger(slog.New(slog.DiscardHandler)), rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))))
	t.Cleanup(func() { api.Close(context.Background()); store.Close() })
	cfg := &config.Config{Owner: 1, Guilds: map[snowflake.ID]config.Guild{
		10: {Users: []snowflake.ID{2}, Roles: []snowflake.ID{50}}, 20: {Users: []snowflake.ID{4}},
	}}
	h.app = New(cfg, store, api, 99, func() (string, time.Duration) { return "Ready", 42 * time.Millisecond })
	h.app.now = func() time.Time { return h.at }
	h.app.start = h.at.Add(-time.Hour)
	return h
}
func (h *harness) RoundTrip(r *http.Request) (*http.Response, error) {
	if h.ack == 0 {
		h.t.Error("REST request before acknowledgment")
	}
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		r.Body.Close()
	}
	var status int
	var resp string
	if r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/webhooks/99/") && strings.HasSuffix(r.URL.Path, "/messages/@original") {
		if typ, args, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); typ == "multipart/form-data" {
			mr := multipart.NewReader(bytes.NewReader(body), args["boundary"])
			for {
				part, err := mr.NextPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					h.t.Fatal(err)
				}
				b, err := io.ReadAll(part)
				if err != nil {
					h.t.Fatal(err)
				}
				if part.FormName() == "payload_json" {
					body = b
				} else {
					h.files[part.FileName()] = b
				}
			}
		}
		if err := json.Unmarshal(body, &h.result); err != nil {
			h.t.Fatal(err)
		}
		resp = `{"id":"701","channel_id":"100"}`
		status = 200
	} else {
		req := request{r.Method, r.URL.Path, r.URL.RawQuery, string(body)}
		h.calls = append(h.calls, req)
		if h.onRequest == nil {
			h.t.Fatalf("unexpected action %s %s", req.method, req.path)
		}
		status, resp = h.onRequest(req)
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(resp)), Request: r}, nil
}

type actorInfo struct {
	user, guild, channel string
	roles                []string
}

var owner = actorInfo{"1", "10", "100", nil}
var trusted = actorInfo{"2", "10", "100", nil}
var member = actorInfo{"3", "10", "100", nil}
var role = actorInfo{"3", "10", "100", []string{"50"}}

type object = map[string]any

func slash(name string, opts ...object) object {
	return object{"type": 1, "name": name, "id": "700", "options": opts}
}
func str(name, value string) object { return object{"type": 3, "name": name, "value": value} }
func table(op string, opts ...object) object {
	return slash("api速查表", object{"name": op, "type": 1, "options": opts})
}
func click(id string) object { return object{"component_type": 2, "custom_id": id} }
func (h *harness) call(who actorInfo, data object) wire {
	h.t.Helper()
	h.ack = 0
	h.form = discord.ModalCreate{}
	h.formJSON = ""
	h.seq++
	h.result = wire{}
	h.files = map[string][]byte{}
	h.calls = nil
	raw := object{
		"id": fmt.Sprint(900 + h.seq), "application_id": "99", "version": 1, "type": 2, "token": rand.Text(),
		"data": data, "channel": object{"id": who.channel, "guild_id": who.guild, "type": 0},
		"guild_id": who.guild, "member": object{"user": object{"id": who.user}, "roles": who.roles, "permissions": "8"},
	}
	if _, ok := data["custom_id"]; ok {
		raw["message"] = object{"flags": 64, "id": "300", "channel_id": who.channel, "author": object{"id": "99"}}
		raw["type"] = 3
		if h.votePanel != "" {
			raw["message"] = object{"flags": 0, "id": h.votePanel, "channel_id": who.channel, "author": object{"id": "99"}}
		}
	}
	if _, ok := data["components"]; ok {
		raw["type"] = 5
		if !h.modalFromCard {
			delete(raw, "message")
		}
	}
	if who.guild == "" {
		delete(raw, "guild_id")
		delete(raw, "member")
		raw["user"] = object{"id": who.user}
		raw["channel"] = object{"id": "123", "type": 1}
	}
	buf, err := json.Marshal(raw)
	if err != nil {
		h.t.Fatal(err)
	}
	i, err := discord.UnmarshalInteraction(buf)
	if err != nil {
		h.t.Fatal(err)
	}
	start := time.Now()
	err = h.app.Handle(h.t.Context(), &events.InteractionCreate{Interaction: i, Respond: func(typ discord.InteractionResponseType, data discord.InteractionResponseData, opts ...rest.RequestOpt) error {
		if time.Since(start) >= 3*time.Second || h.ack != 0 {
			h.t.Error("initial response late or duplicated")
		}
		h.ack = typ
		if typ == discord.InteractionResponseTypeModal {
			form, ok := data.(discord.ModalCreate)
			if !ok {
				h.t.Fatal("bad modal")
			}
			h.form = form
			encoded, err := json.Marshal(form)
			if err != nil {
				h.t.Fatal(err)
			}
			h.formJSON = string(encoded)
			h.result.Content = form.Title
		} else if typ != discord.InteractionResponseTypeDeferredUpdateMessage {
			if typ == discord.InteractionResponseTypeUpdateMessage {
				m, ok := data.(discord.MessageUpdate)
				if !ok || m.AllowedMentions != quiet || h.votePanel != "" {
					h.t.Fatal("unexpected direct update")
				}
			} else if m, ok := data.(discord.MessageCreate); !ok || m.Flags&discord.MessageFlagEphemeral == 0 && !strings.HasPrefix(m.Content, "**Pong!**") {
				h.t.Fatalf("non-private callback %d", typ)
			}
			payload, err := json.Marshal(data)
			if err != nil {
				h.t.Fatal(err)
			}
			if err = json.Unmarshal(payload, &h.result); err != nil {
				h.t.Fatal(err)
			}
		}
		if h.failAck {
			return errors.New("callback failed")
		}
		return nil
	}})
	if h.failAck {
		if err == nil || len(h.calls) > 0 {
			h.t.Fatal("failed ack followed by operation")
		}
		return wire{}
	}
	for _, e := range h.result.Embeds {
		h.result.Content += e.Title + "\n" + e.Description
	}
	if err != nil || h.ack == 0 || h.result.Content == "" {
		h.t.Fatalf("invalid response ack %d / %v", h.ack, err)
	}
	// Discord validates every custom_id, including disabled buttons in other rows.
	seen := make(map[string]string)
	for _, row := range h.result.Components {
		for _, b := range row.Buttons {
			if b.ID == "" {
				continue // Link buttons do not have a custom ID.
			}
			if prev, ok := seen[b.ID]; ok {
				h.t.Fatalf("duplicate custom_id on %q and %q", prev, b.Label)
			}
			seen[b.ID] = b.Label
		}
	}
	return h.result
}

func expect(t *testing.T, r wire, want string) {
	t.Helper()
	if !strings.Contains(r.Content, want) {
		t.Fatalf("wanted %q got %q", want, r.Content)
	}
}

func TestPingAndAccess(t *testing.T) {
	h := setup(t)
	for _, who := range []actorInfo{member, {"1", "30", "300", nil}, {"1", "", "", nil}} {
		expect(t, h.call(who, slash("ping")), denied)
	}
	r := h.call(owner, slash("ping"))
	for _, s := range []string{"Pong!", "42 ms", "0天 1小时 0分钟"} {
		expect(t, r, s)
	}
	expect(t, h.call(member, table("统计")), denied)
	expect(t, h.call(member, slash("说话", str("正文", "hello"))), denied)
	expect(t, h.call(member, slash("撤回")), denied)
}

func addRule(host string) object {
	return table("添加", str("地址", host), str("结论", "good"), str("名称", "测试接口"), str("说明", "说明内容"))
}

func TestCatalogFlow(t *testing.T) {
	h := setup(t)
	const key = "api.example.com"
	expect(t, h.call(role, addRule("https://api.example.com/v1?key=ignored")), "已添加")
	expect(t, h.call(role, addRule(key)), "已收录")
	other := actorInfo{"4", "20", "200", nil}
	expect(t, h.call(other, table("查询", str("地址", "sub.api.example.com"))), "命中规则 `api.example.com`")
	expect(t, h.call(other, table("搜索", str("关键词", "测试"))), key)
	expect(t, h.call(role, table("统计")), "合规 1 条")
	prompt := table("删除", str("地址", key))
	r := h.call(role, prompt)
	button := click(r.button("确认删除"))
	expect(t, h.call(trusted, button), "只有发起人")
	expect(t, h.call(member, button), denied)
	expect(t, h.call(role, click(r.button("取消"))), "已取消")
	expect(t, h.call(role, button), expired)
	expect(t, h.call(role, table("统计")), "合规 1 条")
	button = click(h.call(role, prompt).button("确认删除"))
	expect(t, h.call(trusted, table("修改", str("地址", key), str("名称", "站点"), str("结论", "bad"))), "已修改")
	expect(t, h.call(role, button), "已经变更")
	expect(t, h.call(role, table("统计")), "违规 1 条")
	button = click(h.call(role, prompt).button("确认删除"))
	expect(t, h.call(role, button), "已从全服")
	expect(t, h.call(role, button), expired)
	expect(t, h.call(role, table("查询", str("地址", key))), "未知")
	h.failAck = true
	h.call(trusted, addRule(key))
	h.failAck = false
	expect(t, h.call(role, table("统计")), "共 0 条")
}

func TestTablePagination(t *testing.T) {
	h := setup(t)
	for i := range catalog.PageSize + 1 {
		expect(t, h.call(role, addRule(fmt.Sprintf("%d.example.org", i))), "已添加")
	}
	r := h.call(role, table("搜索", str("关键词", "example.org")))
	next := click(r.button("下一页"))
	expect(t, h.call(member, next), denied)
	p2 := h.call(role, next)
	expect(t, p2, "第 2 页")
	expect(t, h.call(role, click(p2.button("上一页"))), "第 1 页")
}

func inspectMessage(id string, body object) object {
	body["id"] = id
	body["channel_id"] = "100"
	return object{"type": 3, "id": "777", "name": "查成分", "target_id": id, "resolved": object{"messages": object{id: body}}}
}

func TestInspection(t *testing.T) {
	h := setup(t)
	h.call(role, addRule("example.com"))
	data := inspectMessage("222", object{
		"content":            "```\nhttps://abc.example.com:8000/key/ignore.test?auth=private.invalid\n```",
		"embeds":             []object{{"url": "https://abc.example.com/v2", "fields": []object{{"name": "另一个", "value": "unknown.example.org"}}}},
		"referenced_message": object{"content": "reference.test"},
		"attachments":        []object{{"url": "https://attachment.test/a.txt", "filename": "a.txt"}},
	})
	expect(t, h.call(member, data), denied)
	r := h.call(role, data)
	for _, s := range []string{"abc.example.com", "命中 `example.com`", "合规", "未知", "unknown.example.org", "正文", "Embed 1"} {
		expect(t, r, s)
	}
	for _, s := range []string{"ignore.test", "private.invalid", "reference.test", "attachment.test", "auth", "/v2"} {
		if strings.Contains(r.Content, s) {
			t.Fatalf("echoed %s", s)
		}
	}
	if strings.Count(r.Content, "abc.example.com") != 1 {
		t.Fatal("duplicate host")
	}
	expect(t, h.call(owner, data), "30 秒")
	expect(t, h.call(role, inspectMessage("223", object{"content": "今天好"})), "未发现地址")
	expect(t, h.call(role, inspectMessage("224", object{})), "无法读取")
	h.at = h.at.Add(30 * time.Second)
	expect(t, h.call(role, data), "合规")
}

func TestInspectionPagesAndPermissions(t *testing.T) {
	h := setup(t)
	var hosts []string
	for i := range 75 {
		hosts = append(hosts, fmt.Sprintf("abc-%03d.example.org", i))
	}
	request := inspectMessage("2099", object{
		"content": strings.Join(hosts, " "),
		"embeds":  []object{{"image": object{"url": "https://zz.example.org/image?key=ignored.test"}}},
	})
	first := h.call(role, request)
	expect(t, first, "abc-000.example.org")
	expect(t, h.call(member, click(first.button("下一页"))), denied)
	last := first
	for range 10 {
		if id := last.button("下一页"); id != "" {
			last = h.call(role, click(id))
			if len([]rune(last.Content)) > 2000 || strings.Contains(last.Content, "ignored.test") {
				t.Fatal("report length or privacy leak")
			}
		} else {
			break
		}
	}
	expect(t, last, "zz.example.org")
	if last.button("公开本页") != "" {
		t.Fatal("inspection report must be private")
	}
	h.app.store.Close()
	expect(t, h.call(role, inspectMessage("3000", object{"content": "www.example.net"})), "读写异常")
}

func TestButtonReplay(t *testing.T) {
	var p panels
	var won atomic.Int64
	who := caller{identity{10, 100, 3}, config.Trusted}
	now := time.Now()
	key := p.add(who, panel{kind: deletePanel}, now)
	var group sync.WaitGroup
	for range 30 {
		group.Go(func() {
			if action, why := p.resolve(who, buttonID(key, "delete", 0), now); why == "" && p.consume(action.id) {
				won.Add(1)
			}
		})
	}
	group.Wait()
	if won.Load() != 1 {
		t.Fatal("confirmation consumed multiple times")
	}
}
