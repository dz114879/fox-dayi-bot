package fox

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/rest"
)

func TestEmptyCountsAndLookupRespondOnce(t *testing.T) {
	h := setup(t)
	expect(t, h.call(owner, table("统计")), "共 0 条")
	if h.ack != discord.InteractionResponseTypeCreateMessage {
		t.Fatal("deferred empty counts")
	}
	h.call(owner, addRule("sample.example.org"))
	h.call(owner, table("修改", str("地址", "sample.example.org"), str("结论", "bad"), str("名称", "更新")))
	expect(t, h.call(owner, table("查询", str("地址", "sample.example.org"))), "违规")
	if h.ack != discord.InteractionResponseTypeCreateMessage {
		t.Fatal("deferred lookup")
	}
}

func (h *harness) choices(who actorInfo, data object) []discord.AutocompleteChoice {
	h.t.Helper()
	raw, err := json.Marshal(object{
		"id": "321", "application_id": "99", "type": 4, "version": 1, "guild_id": who.guild,
		"channel": object{"id": who.channel, "guild_id": who.guild, "type": 0},
		"member":  object{"user": object{"id": who.user}, "roles": who.roles}, "data": data,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	i, err := discord.UnmarshalInteraction(raw)
	if err != nil {
		h.t.Fatal(err)
	}
	var choices []discord.AutocompleteChoice
	err = h.app.Handle(h.t.Context(), &events.InteractionCreate{Interaction: i, Respond: func(typ discord.InteractionResponseType, data discord.InteractionResponseData, _ ...rest.RequestOpt) error {
		res, ok := data.(discord.AutocompleteResult)
		if choices != nil || typ != discord.InteractionResponseTypeAutocompleteResult || !ok || res.Choices == nil {
			h.t.Fatal("missing or duplicate autocomplete reply")
		}
		choices = res.Choices
		return nil
	}})
	if err != nil || choices == nil {
		h.t.Fatal("autocomplete", err)
	}
	return choices
}

func TestAddressChoices(t *testing.T) {
	h := setup(t)
	for i := 0; i < 27; i++ {
		h.call(owner, addRule(fmt.Sprintf("node%02d.example.org", i)))
	}
	raw, _ := json.Marshal(Commands())
	if strings.Count(string(raw), `"autocomplete":true`) < 4 {
		t.Fatal("missing autocomplete")
	}
	for _, tc := range []struct {
		user, sub, q string
		n            int
	}{
		{"1", "查询", "", 25}, {"2", "修改", "node26", 1}, {"2", "删除", "node0", 10}, {"1", "添加", "NODE26", 1}, {"3", "查询", "", 0},
	} {
		who := owner
		who.user = tc.user
		choices := h.choices(who, table(tc.sub, object{"type": 3, "name": "地址", "focused": true, "value": tc.q}))
		if len(choices) != tc.n {
			t.Fatalf("unexpected choices %s %d", tc.sub, len(choices))
		}
		for _, c := range choices {
			if !strings.HasSuffix(c.(discord.AutocompleteChoiceString).Value, ".example.org") {
				t.Fatal("bad value")
			}
		}
	}
	for _, option := range []object{str("地址", ""), {"type": 3, "name": "编号", "focused": true, "value": ""}, {"type": 3, "name": "地址", "focused": true, "value": 7}} {
		if len(h.choices(owner, table("查询", option))) != 0 {
			t.Fatal("suggestions for invalid input")
		}
	}
}

func TestBatchChoices(t *testing.T) {
	for _, mode := range []string{"全部保留旧结论", "全部使用新结论", "手动选择保留结论"} {
		t.Run(mode, func(t *testing.T) {
			h := setup(t)
			for _, host := range []string{"a.example.com", "b.example.com"} {
				h.call(owner, addRule(host))
			}
			h.app.fetch = func(_ context.Context, _ discord.Attachment, _ int) ([]byte, error) {
				return []byte(`[{"host":"a.example.com","name":"新甲","verdict":"bad"},{"host":"b.example.com","name":"新乙","verdict":"bad"},{"host":"c.example.com","name":"新增","verdict":"good"}]`), nil
			}
			d := table("导入", object{"type": 11, "name": "名单", "value": "881"})
			d["resolved"] = object{"attachments": object{"881": object{"id": "881", "filename": "test.json"}}}
			r := h.call(owner, d)
			button := r.button(mode)
			if button == "" {
				t.Fatal(r)
			}
			r = h.call(owner, click(button))
			expect(t, h.call(owner, click(button)), expired)
			if mode == "手动选择保留结论" {
				expect(t, r, "新甲")
				r = h.call(owner, click(r.button("保留旧结论")))
				if r.button("确认导入") != "" {
					t.Fatal("premature apply")
				}
				expect(t, r, "新乙")
				id := strings.Split(r.button("使用新结论"), ":")[1]
				expect(t, h.call(owner, click(buttonID(id, "import", 0))), "请先选择所有冲突")
				expect(t, h.call(owner, click(buttonID(id, "pickNew", 2))), expired)
				expect(t, h.call(owner, click(buttonID(id, "delete", 0))), expired)
				r = h.call(owner, click(r.button("使用新结论")))
			}
			expect(t, h.call(owner, table("统计")), "共 2 条")
			expect(t, h.call(owner, click(r.button("确认导入"))), "已新增 1 条")
			n := map[string]int{"全部保留旧结论": 0, "全部使用新结论": 2, "手动选择保留结论": 1}[mode]
			expect(t, h.call(owner, table("统计")), fmt.Sprintf("违规 %d 条", n))
		})
	}
}
