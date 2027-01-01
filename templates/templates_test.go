package templates

import (
	"errors"
	"fox-dayi-bot/internal/storage"
	"fox-dayi-bot/internal/view"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitializeAndPreflight(t *testing.T) {
	ctx := t.Context()
	db, err := storage.Open(ctx, filepath.Join(t.TempDir(), "temp.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if !errors.Is(Ready(ctx, db), ErrMissing) {
		t.Fatal("accepted empty config")
	}
	seed := Seed{Third: "A", Cloud: "B", Flush: "C", Verify: "V", Appeal: "R"}
	c, err := seed.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	c.Essays[0].Body = ""
	if Initialize(ctx, db, c) == nil {
		t.Fatal("accepted empty body")
	}
	c.Essays[0].Body = "A"
	if err = Initialize(ctx, db, c); err != nil {
		t.Fatal(err)
	}
	if Initialize(ctx, db, c) == nil || Ready(ctx, db) != nil {
		t.Fatal("initialization not exclusive")
	}
	if _, err = db.Exec(`INSERT INTO cases(user_id,actor,guild,channel,message,mode,reason,reason_key,scopes,phase,created_ms,updated_ms) VALUES('4','1','2','3','5','appointment','A','third','[]','waiting',1,1)`); err != nil {
		t.Fatal(err)
	}
	if err = Ready(ctx, db); err == nil || !strings.Contains(err.Error(), "#1") {
		t.Fatal(err)
	}
}
func TestPublicBudget(t *testing.T) {
	s := Snapshot{Reason: "原因", Specific: "第一段", Public: "第二段"}
	msg := s.Announcement("44", "2", 2, 5, 12)
	if msg != "<@44> 因原因被要求重新答题。执行者：<@2>\n\n**本次计作：** 2 次\n**累计处罚：** 5 次\n\n第一段\n\n第二段\n\n预约编号：#12" {
		t.Fatal(msg)
	}
	id := strings.Repeat("9", 20)
	s.Public += strings.Repeat("字", 2000-view.Units(s.Announcement(id, id, 2, 1<<63-1, 1<<63-1)))
	if !FitsPublic(s.Reason, s.Specific, s.Public) || FitsPublic(s.Reason, s.Specific, s.Public+"字") {
		t.Fatal("public budget")
	}
}

func TestLosslessSplit(t *testing.T) {
	for _, s := range []string{strings.Repeat("💡", 1000), strings.Repeat("字", 1999) + "💡", strings.Repeat("a\n\n字\n", 810), strings.Repeat("你", 4000)} {
		parts := Split(s, 2000)
		if strings.Join(parts, "") != s || view.Units(s) == 2000 && len(parts) != 1 {
			t.Fatal(len(parts))
		}
		for _, p := range parts {
			if view.Units(p) > 2000 || strings.Contains(p, "�") {
				t.Fatal(view.Units(p))
			}
		}
	}
}
