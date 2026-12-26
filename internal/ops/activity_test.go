package ops

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fox-dayi-bot/internal/storage"
)

func TestDailyCountsSurviveRestartAndMidnight(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.sqlite")
	db, err := storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	yesterday := time.Date(2026, 10, 1, 15, 59, 59, 0, time.UTC)
	today := yesterday.Add(time.Second)
	for _, at := range []time.Time{yesterday.AddDate(0, 0, -6), yesterday, today, today} {
		if err = Record(db, at, nil); err != nil {
			t.Fatal(err)
		}
	}
	c := WorkflowEvent("role_unknown")
	if err = Record(db, today, &c); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = storage.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	text := Business(t.Context(), Status{Now: today, DB: db})
	for _, want := range []string{"今日命令 · 2　异常 · 1", "近 7 天命令 · 3　异常 · 1", PendingRole.String()} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
	for name, want := range map[string]Code{"broadcast-check": Broadcast, "delivery_dm_unknown": PendingDelivery, "delete_unknown": PendingVote, "recovery_failed": Recovery, "task_interrupted": Scheduler, "arbitrary": Moderation} {
		if workflow := WorkflowEvent(name); workflow != want {
			t.Error(name, workflow)
		}
	}
}
