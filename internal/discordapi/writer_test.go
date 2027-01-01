package discordapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"fox-dayi-bot/internal/community"
	"fox-dayi-bot/internal/config"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
)

type inspect func(*http.Request) (*http.Response, error)

func (f inspect) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func response(code int, text string) *http.Response {
	return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(text))}
}
func mockWriter(t *testing.T, rt inspect) Writer {
	api := rest.New(rest.NewClient("", rest.WithURL("https://local.invalid"), rest.WithHTTPClient(&http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}), rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))))
	t.Cleanup(func() { api.Close(t.Context()) })
	return Writer{Reader{API: api}}
}
func TestMutationErrorIsNeverReplayed(t *testing.T) {
	for _, code := range []int{0, 204, 403, 503} {
		calls := 0
		w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
			calls++
			audit, _ := url.QueryUnescape(r.Header.Get("X-Audit-Log-Reason"))
			expected := "DELETE"
			if calls == 2 {
				expected = "PUT"
			}
			if r.Method != expected || r.URL.Path != "/guilds/1/members/44/roles/10" || !strings.Contains(audit, "case 23 action 24 attempt 2") {
				t.Error(r.Method, r.URL.Path, audit)
			}
			if code == 0 {
				return nil, errors.New("connection lost")
			}
			return response(code, `{"code":50013}`), nil
		})
		op := community.Change{ActionID: 24, CaseID: 23, Attempt: 2, Guild: 1, User: 44, Role: 10}
		want := community.Unknown
		if code == 204 {
			want = community.Done
		}
		if code == 403 {
			want = community.Failed
		}
		if got := w.ChangeRole(t.Context(), op); got != want || calls != 1 {
			t.Fatal(code, got, calls)
		}
		op.Restore = true
		if got := w.ChangeRole(t.Context(), op); got != want || calls != 2 {
			t.Fatal(code, got, calls)
		}
	}
}
func TestForwardAndBallotPayloads(t *testing.T) {
	src := community.Message{Guild: 1, Channel: 10, ID: 200, Author: 202}
	count := 0
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		count++
		if r.URL.Path != "/channels/70/messages" || r.Method != "POST" {
			t.Errorf("unexpected destination %s", r.URL.Path)
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var body struct {
			Ref      *discord.MessageReference `json:"message_reference"`
			Mentions *discord.AllowedMentions  `json:"allowed_mentions"`
			Embeds   []discord.Embed           `json:"embeds"`
		}
		if err = json.Unmarshal(b, &body); err != nil {
			t.Error(err)
		}
		if body.Mentions == nil || len(body.Mentions.Parse) != 0 {
			t.Error("mentions enabled")
		}
		if count <= 2 {
			if body.Ref == nil || body.Ref.Type != discord.MessageReferenceTypeForward || *body.Ref.MessageID != 200 || *body.Ref.ChannelID != 10 {
				t.Error("missing forward source")
			}
			if count == 2 {
				return response(200, `{"id":"9","channel_id":"70"}`), nil
			}
			return response(200, `{"id":"8","channel_id":"70","message_reference":{"type":1,"message_id":"200","channel_id":"10"},"message_snapshots":[{"message":{"content":"test"}}]}`), nil
		}
		if count == 3 && (!strings.Contains(string(b), VoteID(8, true)) || !strings.Contains(string(b), VoteID(8, false))) {
			t.Error("buttons not bound")
		}
		if count == 4 && len(body.Embeds) != 1 {
			t.Error("management embed count")
		}
		return response(200, fmt.Sprintf(`{"id":"%d","channel_id":"70"}`, count+10)), nil
	})
	d := community.Delivery{Guild: 1, Source: src, Channel: 70, Kind: "snapshot", CaseID: 8}
	if r := w.Deliver(t.Context(), d); r.Outcome != community.Done || !r.Snapshot || r.ID != 8 {
		t.Fatal(r)
	}
	if r := w.Deliver(t.Context(), d); r.Snapshot {
		t.Fatal("link-only response accepted")
	}
	d.Kind = "vote"
	d.Text = "示例"
	if r := w.Deliver(t.Context(), d); r.Outcome != community.Done {
		t.Fatal(r)
	}
	d.Kind = "card"
	w.Deliver(t.Context(), d)
	d.Kind = "delete_original"
	d.Message = 9
	if r := w.Deliver(t.Context(), d); r.Outcome != community.Failed || count != 4 {
		t.Fatal("wrong deletion target")
	}
}

func TestForwardToManagementGuild(t *testing.T) {
	source := community.Message{Guild: 20, Channel: 21, ID: 22}
	d := community.Delivery{Guild: 10, Channel: 11, Source: source, Kind: "snapshot"}
	for _, tc := range []struct {
		name          string
		guild, origin ID
		snapshot      bool
	}{
		{"cross-guild", 10, 20, true},
		{"wrong origin", 10, 10, false},
		{"wrong destination", 20, 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
				var body struct {
					Ref discord.MessageReference `json:"message_reference"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				ref := body.Ref
				if r.Method != "POST" || r.URL.Path != "/channels/11/messages" || ref.Type != discord.MessageReferenceTypeForward ||
					ref.GuildID == nil || *ref.GuildID != 20 || ref.ChannelID == nil || *ref.ChannelID != 21 || ref.MessageID == nil || *ref.MessageID != 22 {
					t.Fatal("forward lost its source or target", ref)
				}
				return response(200, fmt.Sprintf(`{"id":"12","guild_id":"%d","channel_id":"11","message_reference":{"type":1,"guild_id":"%d","channel_id":"21","message_id":"22"},"message_snapshots":[{"message":{"content":"test"}}]}`, tc.guild, tc.origin)), nil
			})
			if got := w.Deliver(t.Context(), d); got.Snapshot != tc.snapshot || (tc.snapshot && got.Outcome != community.Done) {
				t.Fatal(got)
			}
		})
	}
}

func TestMemberPresenceAndRoles(t *testing.T) {
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/guilds/1/members/5":
			return response(404, `{"code":10007}`), nil
		case "/guilds/1/members/6":
			return response(403, `{"code":50013}`), nil
		case "/guilds/1/members/7":
			return response(200, `{"user":{"id":"7","username":"test","bot":true},"roles":["11"]}`), nil
		case "/guilds/1/roles":
			return response(200, `[{"id":"1"},{"id":"11"}]`), nil
		case "/guilds/2/roles":
			return response(200, `[]`), nil
		default:
			t.Error(r.URL.Path)
			return response(500, "{}"), nil
		}
	})
	ctx := t.Context()
	if m, err := w.Member(ctx, 1, 5); err != nil || m.Present {
		t.Fatal(m, err)
	}
	if _, err := w.Member(ctx, 1, 6); !errors.Is(err, community.ErrUnavailable) {
		t.Fatal("permission error treated as absence")
	}
	if m, err := w.Member(ctx, 1, 7); err != nil || !m.Present || !m.Bot || m.Name != "test" || len(m.Roles) != 1 {
		t.Fatal(m, err)
	}
	if ok, err := w.RoleExists(ctx, 1, 11); !ok || err != nil {
		t.Fatal(err)
	}
	if ok, err := w.RoleExists(ctx, 1, 12); ok || err != nil {
		t.Fatal(err)
	}
	if _, err := w.RoleExists(ctx, 2, 12); err == nil {
		t.Fatal("incomplete role list accepted")
	}
}

func TestBookingReply(t *testing.T) {
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		var m discord.MessageCreate
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Fatal(err)
		}
		if r.URL.Path != "/channels/10/messages" || m.MessageReference == nil || *m.MessageReference.MessageID != 200 || m.AllowedMentions == nil || m.AllowedMentions.RepliedUser || len(m.AllowedMentions.Parse) != 0 || len(m.Components) != 0 || len(m.Embeds) != 1 || m.Embeds[0].Footer.Text != "预约编号：#8" {
			t.Fatal(m)
		}
		return response(200, `{"id":"9","channel_id":"10"}`), nil
	})
	if r := w.Deliver(t.Context(), community.Delivery{Kind: "appointment", Guild: 1, Channel: 10, Source: community.Message{ID: 200, Channel: 10, Guild: 1}, Text: "@everyone", Footer: "预约编号：#8"}); r.Outcome != community.Done {
		t.Fatal(r)
	}
}

func TestSilentAnnouncementFallback(t *testing.T) {
	for _, code := range []int{200, 404, 502} {
		count := 0
		w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
			count++
			var m discord.MessageCreate
			if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
				t.Fatal(err)
			}
			if r.URL.Path != "/channels/10/messages" || m.Content != "@everyone" || len(m.Embeds) != 0 || (m.MessageReference != nil) != (count == 1) || m.AllowedMentions == nil || m.AllowedMentions.RepliedUser || len(m.AllowedMentions.Parse) != 0 {
				t.Fatal(m)
			}
			if count == 1 && code != 200 {
				return response(code, `{"code":10008,"message":"Unknown Message"}`), nil
			}
			return response(200, `{"id":"9","channel_id":"10"}`), nil
		})
		result := w.Deliver(t.Context(), community.Delivery{Kind: "public", Guild: 1, Channel: 10, Source: community.Message{ID: 200, Channel: 10, Guild: 1}, Text: "@everyone"})
		if (count == 2) != (code == 404) || (result.Outcome == community.Done) != (code != 502) {
			t.Fatal(code, count, result)
		}
	}
}
func TestNoticeMultipartAndQuietMentions(t *testing.T) {
	files := []community.TextFile{{Name: "third-修改前.txt", Text: "**之前**\n@everyone\n"}, {Name: "third-修改后.txt", Text: "\nhttps://example.org/a\n🦊"}}
	calls := 0
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.Path != "/channels/70/messages" {
			t.Fatal(r.URL)
		}
		mr, err := r.MultipartReader()
		if err != nil {
			t.Fatal(err)
		}
		parts := map[string]string{}
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			buf, err := io.ReadAll(p)
			if err != nil {
				t.Fatal(err)
			}
			parts[p.FileName()] = string(buf)
		}
		for _, f := range files {
			if parts[f.Name] != f.Text {
				t.Fatal(parts)
			}
		}
		var body struct {
			Embeds   []discord.Embed
			Mentions *discord.AllowedMentions `json:"allowed_mentions"`
		}
		if err := json.Unmarshal([]byte(parts[""]), &body); err != nil || len(body.Embeds) != 1 || body.Mentions == nil || len(body.Mentions.Parse) != 0 || body.Mentions.RepliedUser {
			t.Fatal(parts, err)
		}
		return response(200, `{"id":"310","channel_id":"70"}`), nil
	})
	result := w.Deliver(t.Context(), community.Delivery{Kind: "notice_log", Guild: 1, Channel: 70, Text: "测试 <@2>", Title: "处罚配置变更", Files: files})
	if calls != 1 || result.Outcome != community.Done {
		t.Fatal(calls, result)
	}
}
func TestAttachFilesOnlyForLogs(t *testing.T) {
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/guilds/11":
			perm := discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionEmbedLinks | discord.PermissionSendMessages
			return response(200, fmt.Sprintf(`{"id":"11","owner_id":"1","roles":[{"id":"11","permissions":"%d"}]}`, perm)), nil
		case "/guilds/11/members/99":
			return response(200, `{"user":{"id":"99","bot":true},"roles":[]}`), nil
		default:
			return response(200, fmt.Sprintf(`{"id":"%s","type":0,"guild_id":"11"}`, strings.TrimPrefix(r.URL.Path, "/channels/"))), nil
		}
	})
	for _, vote := range []ID{30, 32} {
		found := w.CheckGuild(t.Context(), 11, 99, config.Guild{Vote: vote, Logs: []ID{30, 31}})
		if len(found) != 2 || found[0].Resource != 30 || found[1].Resource != 31 || !strings.Contains(found[0].Reason, "附加文件") {
			t.Fatal(found)
		}
	}
}
func TestDirectWire(t *testing.T) {
	calls := 0
	w := mockWriter(t, func(r *http.Request) (*http.Response, error) {
		calls++
		switch r.URL.Path {
		case "/users/@me/channels":
			var recipient struct {
				ID string `json:"recipient_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&recipient); err != nil || recipient.ID != "22" {
				t.Fatal(err, recipient)
			}
			return response(200, `{"id":"44","type":1}`), nil
		case "/channels/44/messages":
			var msg discord.MessageCreate
			if err := json.NewDecoder(r.Body).Decode(&msg); err != nil || msg.Content != "**测试** @everyone\n<@22>" || len(msg.Embeds) != 0 || msg.AllowedMentions == nil || len(msg.AllowedMentions.Parse) > 0 || msg.AllowedMentions.RepliedUser {
				t.Fatal(err, msg)
			}
			return response(200, `{"id":"812","channel_id":"44"}`), nil
		default:
			t.Fatal(r.URL)
			return nil, nil
		}
	})
	r := w.Deliver(t.Context(), community.Delivery{Kind: "dm_0002", Guild: 10, User: 22, Text: "**测试** @everyone\n<@22>"})
	if calls != 2 || r.Outcome != community.Done || r.ID != 812 {
		t.Fatal(calls, r)
	}
}
