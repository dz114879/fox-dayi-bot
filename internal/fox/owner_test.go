package fox

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestOwnerForwardAndReply(t *testing.T) {
	h := setup(t)
	for _, thread := range []int{0, 11, 12} {
		h.onRequest = func(r request) (int, string) {
			switch r.method + " " + r.path {
			case "GET /channels/200":
				return 200, fmt.Sprintf(`{"id":"200","guild_id":"20","type":%d,"parent_id":"29","name":"示例"}`, thread)
			case "GET /channels/200/messages/333":
				return 200, `{"id":"333","channel_id":"200","author":{"id":"3"}}`
			case "POST /channels/200/messages":
				return 200, `{"id":"334","channel_id":"200","author":{"id":"99"}}`
			case "POST /channels/100/messages":
				return 200, `{"id":"335","channel_id":"100","author":{"id":"99"}}`
			default:
				t.Fatalf("unexpected %s %s", r.method, r.path)
				return 404, ""
			}
		}
		r := h.call(owner, slash("说话", str("正文", "@everyone 你好"), str("消息链接", "https://discord.com/channels/20/200/333")))
		expect(t, r, "已发送")
		if len(h.calls) != 3 {
			t.Fatal("request count", len(h.calls))
		}
		var sent struct {
			Content   string `json:"content"`
			Reference struct {
				Message string `json:"message_id"`
				Channel string `json:"channel_id"`
				Guild   string `json:"guild_id"`
				Require bool   `json:"fail_if_not_exists"`
			} `json:"message_reference"`
			Allowed struct {
				Parse []string `json:"parse"`
				Reply bool     `json:"replied_user"`
			} `json:"allowed_mentions"`
		}
		if err := json.Unmarshal([]byte(h.calls[2].body), &sent); err != nil {
			t.Fatal(err)
		}
		if sent.Content != "@everyone 你好" || sent.Reference.Message != "333" || sent.Reference.Guild != "20" || sent.Reference.Channel != "200" || !sent.Reference.Require || !sent.Allowed.Reply || len(sent.Allowed.Parse) != 3 {
			t.Fatalf("bad payload %+v", sent)
		}
	}
	expect(t, h.call(owner, slash("说话", str("正文", "普通发言"))), "已发送")
	if len(h.calls) != 1 || strings.Contains(h.calls[0].body, "message_reference") || strings.Contains(h.calls[0].body, "embeds") {
		t.Fatal(h.calls)
	}
}

func TestInvalidLinksAndFailures(t *testing.T) {
	h := setup(t)
	for _, bad := range []string{
		"", "https://discord.com@invalid.test/channels/10/100/333", "https://discord.com/channels/10/100/333/private",
		"http://discord.com/channels/10/100/333", "https://discord.com/channels/@me/100/333", "https://discord.com/channels/10/100/0",
		"https://discord.com/channels/30/200/333", "https://discord.com.invalid/channels/10/100/333",
	} {
		got := h.call(owner, slash("说话", str("正文", "文字"), str("消息链接", bad)))
		if strings.Contains(got.Content, "已发送") || len(h.calls) != 0 {
			t.Fatal(bad, got)
		}
	}
	for _, scenario := range []string{"wrongGuild", "forbidden", "missing", "changedChannel", "sendDenied"} {
		h.onRequest = func(r request) (int, string) {
			switch r.method + " " + r.path {
			case "GET /channels/200":
				if scenario == "forbidden" {
					return 403, `{"message":"denied"}`
				}
				if scenario == "wrongGuild" {
					return 200, `{"id":"200","guild_id":"10","type":0}`
				}
				return 200, `{"id":"200","guild_id":"20","type":0}`
			case "GET /channels/200/messages/333":
				if scenario == "missing" {
					return 404, `{"message":"gone"}`
				}
				if scenario == "changedChannel" {
					return 200, `{"id":"333","channel_id":"100"}`
				}
				return 200, `{"id":"333","channel_id":"200"}`
			case "POST /channels/200/messages":
				if scenario != "sendDenied" {
					t.Fatal("message should not be sent")
				}
				return 403, `{"message":"denied"}`
			default:
				t.Fatal("unexpected API call")
				return 404, ""
			}
		}
		got := h.call(owner, slash("说话", str("正文", "文字"), str("消息链接", "https://discord.com/channels/20/200/333")))
		if strings.Contains(got.Content, "已发送") {
			t.Fatal(scenario)
		}
		if scenario == "wrongGuild" && len(h.calls) != 1 {
			t.Fatal("read message from wrong guild")
		}
	}
}

func TestRecallByLink(t *testing.T) {
	h := setup(t)
	for _, tc := range []struct {
		author   string
		status   int
		want     string
		requests int
	}{{"3", 204, "只能撤回", 2}, {"99", 403, "撤回未获确认", 3}, {"99", 204, "已撤回", 3}} {
		h.onRequest = func(r request) (int, string) {
			switch r.method + " " + r.path {
			case "GET /channels/200":
				return 200, `{"id":"200","guild_id":"20","type":11}`
			case "GET /channels/200/messages/333":
				return 200, fmt.Sprintf(`{"id":"333","channel_id":"200","author":{"id":"%s"}}`, tc.author)
			case "DELETE /channels/200/messages/333":
				return tc.status, ""
			default:
				t.Fatal("unexpected API call")
				return 404, ""
			}
		}
		expect(t, h.call(owner, slash("撤回", str("消息链接", "https://discord.com/channels/20/200/333"))), tc.want)
		if len(h.calls) != tc.requests {
			t.Fatal(tc, len(h.calls))
		}
	}
}

func TestRecallRecentBoundary(t *testing.T) {
	h := setup(t)
	for _, pos := range []int{1, 100, 101} {
		h.onRequest = func(r request) (int, string) {
			if r.method == "GET" && r.path == "/channels/100/messages" {
				q, _ := url.ParseQuery(r.query)
				if q.Get("limit") != "100" || len(q) != 1 {
					t.Error(r.query)
				}
				var msgs []object
				for k := 1; k <= 101; k++ {
					author := "9"
					if k == pos || k == 101 {
						author = "99"
					}
					msgs = append(msgs, object{"id": fmt.Sprint(900 - k), "author": object{"id": author}, "channel_id": "100"})
				}
				data, _ := json.Marshal(msgs)
				return 200, string(data)
			}
			if pos <= 100 && r.method == "DELETE" && r.path == fmt.Sprintf("/channels/100/messages/%d", 900-pos) {
				return 204, ""
			}
			t.Fatal("incorrect delete", r)
			return 400, ""
		}
		r := h.call(owner, slash("撤回"))
		if pos <= 100 {
			expect(t, r, "已撤回")
		} else {
			expect(t, r, "最近 100 条")
		}
	}
}
