package ops

import (
	"path/filepath"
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
	for _, tc := range []struct {
		day  time.Time
		kind string
		want int
	}{{yesterday, "command", 1}, {today, "command", 2}, {today, PendingRole.String(), 1}} {
		var got int
		if err := db.QueryRow("SELECT amount FROM daily_operations WHERE day=? AND kind=?", tc.day.In(Beijing).Format(time.DateOnly), tc.kind).Scan(&got); err != nil || got != tc.want {
			t.Fatal(got, err)
		}
	}
	for name, want := range map[string]Code{"broadcast-check": Broadcast, "delivery_dm_unknown": PendingDelivery, "delete_unknown": PendingVote, "recovery_failed": Recovery, "task_interrupted": Scheduler, "arbitrary": Moderation} {
		if workflow := WorkflowEvent(name); workflow != want {
			t.Error(name, workflow)
		}
	}
}
