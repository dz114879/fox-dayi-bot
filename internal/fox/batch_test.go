package fox

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

func TestPrivateBatchCommands(t *testing.T) {
	h := setup(t)
	data := table("导入", object{"type": 11, "name": "名单", "value": "881"})
	data["resolved"] = object{"attachments": object{"881": object{"id": "881", "filename": "fox.json", "url": "https://cdn.discordapp.com/attachments/100/881/fox.json"}}}
	fetched := 0
	raw := `[{"host":"https://abc.example:10/path?hide=v","name":"示例主机","verdict":"bad"}]`
	h.app.fetch = func(_ context.Context, a discord.Attachment, n int) ([]byte, error) {
		fetched++
		if a.ID != 881 || n <= 0 {
			t.Error("attachment")
		}
		return []byte(raw), nil
	}
	expect(t, h.call(trusted, data), denied)
	expect(t, h.call(role, table("导出")), denied)
	if fetched != 0 || len(h.files) > 0 {
		t.Fatal("non-owner got access")
	}
	r := h.call(owner, data)
	expect(t, r, "适用范围扩大")
	if strings.Contains(r.Content, "hide") {
		t.Fatal(r)
	}
	expect(t, h.call(owner, click(r.button("取消"))), "取消导入")
	expect(t, h.call(owner, table("统计")), "共 0 条")
	r = h.call(owner, data)
	confirm := r.button("确认导入")
	h.app.cfg.Owner = 2
	expect(t, h.call(owner, click(confirm)), denied)
	h.app.cfg.Owner = 1
	expect(t, h.call(owner, click(confirm)), "已新增 1 条")
	expect(t, h.call(owner, click(confirm)), expired)
	expect(t, h.call(owner, table("导出")), "1 条")
	file := h.files["fox-hosts.json"]
	if !bytes.Contains(file, []byte("abc.example")) || bytes.Contains(file, []byte("hide")) {
		t.Fatal("invalid export")
	}
	raw = string(file)
	expect(t, h.call(owner, data), "已经一致")
	raw = strings.Replace(raw, "bad", "good", 1)
	r = h.call(owner, data)
	expect(t, r, "与现有规则冲突")
	if r.button("确认导入") != "" {
		t.Fatal("conflict accepted")
	}
}
