package moderation

import (
	"strings"
	"testing"

	"fox-dayi-bot/internal/community"
)

func TestLegacyDescriptionAvoidsBlankAndFakeFields(t *testing.T) {
	r := Report{Case: Case{
		ID: 7, Mode: "legacy", Phase: "revoked", Weight: 1,
		Source: community.Message{Author: 44},
	}}
	text := r.Description()
	for _, want := range []string{
		"记录 #7 · 旧版 · 已撤销",
		"目标 <@44> · 执行者 未记录",
		"原因：未记录",
		"小作文：未记录 · 计作 1 次 · 当前有效 0 次",
		"创建 未记录",
		"原消息 · 未记录",
	} {
		if !strings.Contains(text, want) {
			t.Fatal(want, text)
		}
	}
	for _, unwanted := range []string{"<@0>", "<@&0>", "https://", "小作文： ·", "原因：\n", "\n\n"} {
		if strings.Contains(text, unwanted) {
			t.Fatal(unwanted, text)
		}
	}
}

func TestLegacyDescriptionRejectsPartialAndSyncLinks(t *testing.T) {
	for _, r := range []Report{
		{Case: Case{ID: 1, Mode: "legacy", Phase: "active", Weight: 1, Source: community.Message{Guild: 1, Author: 44}}},
		{Case: Case{ID: 2, Mode: "legacy", Phase: "active", Weight: 1, Origin: "legacy.sync", Source: community.Message{Guild: 1, Channel: 2, ID: 3, Author: 44}}},
	} {
		if text := r.Description(); strings.Contains(text, "https://") {
			t.Fatal(text)
		}
	}
	valid := Report{Case: Case{ID: 3, Mode: "legacy", Phase: "active", Weight: 1, Source: community.Message{Guild: 1, Channel: 2, ID: 3, Author: 44}}}
	if text := valid.Description(); !strings.Contains(text, "https://discord.com/channels/1/2/3") {
		t.Fatal(text)
	}
}
